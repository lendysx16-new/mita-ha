import json
import os
import subprocess
import threading

from . import geo, helper, outbound_health, outbound_subscriptions, storage


class NativeTask:
    def __init__(self, kind, publish, stop_event):
        self.kind = kind
        self.publish = publish
        self.stop_event = stop_event
        self.lock = threading.Lock()
        self.process = None
        self.thread = threading.Thread(target=self.run, name=f"go-{kind}-worker", daemon=True)

    def start(self):
        self.thread.start()

    def run(self):
        delay = 1
        while not self.stop_event.is_set():
            process = None
            try:
                with self.lock:
                    if self.stop_event.is_set():
                        return
                    process = subprocess.Popen(
                        [helper.helper_bin(), "background-worker", self.kind],
                        stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, bufsize=1,
                        env={**os.environ, "MITA_HTTP_DATA_DIR": str(storage.DATA_DIR)},
                    )
                    self.process = process
                for line in process.stdout:
                    if self.stop_event.is_set():
                        break
                    event = json.loads(line)
                    if event.get("kind") != self.kind:
                        raise ValueError("unexpected worker publication")
                    try:
                        result = self.publish(event["payload"], self.stop_event)
                        reply = {"ok": True, "down": result or []}
                    except (ValueError, KeyError, TypeError, OSError, RuntimeError):
                        reply = {"ok": False}
                    process.stdin.write(json.dumps(reply) + "\n")
                    process.stdin.flush()
                    delay = 1
            except (ValueError, KeyError, TypeError, OSError):
                pass
            finally:
                if process is not None:
                    self.terminate(process)
                    for stream in (process.stdin, process.stdout):
                        try:
                            stream.close()
                        except OSError:
                            pass
                    with self.lock:
                        if self.process is process:
                            self.process = None
            if self.stop_event.is_set():
                return
            print(f"[web] Go {self.kind} worker exited; retrying in {delay}s", flush=True)
            if self.stop_event.wait(delay):
                return
            delay = min(delay * 2, 60)

    @staticmethod
    def terminate(process):
        if process.poll() is None:
            try:
                process.terminate()
                process.wait(timeout=3)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
            except ProcessLookupError:
                process.wait()

    def stop(self):
        with self.lock:
            process = self.process
        if process is not None:
            self.terminate(process)


def start_workers(stop_event):
    health = outbound_health.NativeHealthPublisher()
    tasks = [
        NativeTask("geo", geo.apply_fresh_snapshots, stop_event),
        NativeTask("health", health.publish, stop_event),
        NativeTask("subscriptions", outbound_subscriptions.apply_refresh_results, stop_event),
    ]
    for task in tasks:
        task.start()
    return tasks

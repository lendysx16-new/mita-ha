package outbound

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

type Bridge struct {
	binary string
	cmd    *exec.Cmd
	done   chan struct{}
	dir    string
}

func (b *Bridge) Running() bool {
	if b.cmd == nil {
		return false
	}
	select {
	case <-b.done:
		return false
	default:
		return true
	}
}

func (b *Bridge) Stop() {
	if b.cmd != nil {
		if b.Running() {
			_ = b.cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-b.done:
			case <-time.After(3 * time.Second):
				_ = b.cmd.Process.Kill()
				<-b.done
			}
		}
		b.cmd = nil
	}
	if b.dir != "" {
		_ = os.RemoveAll(b.dir)
		b.dir = ""
	}
}

func (b *Bridge) Check(config json.RawMessage) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.binary, "check", "-c", "/dev/stdin")
	cmd.Stdin = bytesReader(config)
	output, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	var exit *exec.ExitError
	if ctx.Err() == nil && errors.As(err, &exit) {
		detail := lastLine(output)
		if detail != "" {
			return fmt.Errorf("awgm-box rejected the configuration: %s", detail)
		}
		return errors.New("awgm-box rejected the configuration")
	}
	return errors.New("could not validate the awgm-box configuration")
}

func (b *Bridge) Start(config json.RawMessage) error {
	if b.Running() {
		return errors.New("awgm-box is already running")
	}
	b.Stop()
	var parsed struct {
		Inbounds []struct {
			Port int `json:"listen_port"`
		}
	}
	if err := json.Unmarshal(config, &parsed); err != nil {
		return err
	}
	ports := map[int]bool{}
	for _, inbound := range parsed.Inbounds {
		port := inbound.Port
		if port < 1 || port > 65535 {
			return errors.New("invalid awgm-box listener port")
		}
		listener, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			return fmt.Errorf("awgm-box needs loopback port %d to be free", port)
		}
		listener.Close()
		ports[port] = true
	}
	dir, err := os.MkdirTemp("", "mita-awgm-box-")
	if err != nil {
		return err
	}
	b.dir = dir
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, config, 0600); err != nil {
		b.Stop()
		return err
	}
	cmd := exec.Command(b.binary, "run", "-c", path)
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	// The Go worker owns the child. No command output or credentials enter RPC stdout.
	if err := cmd.Start(); err != nil {
		b.Stop()
		return err
	}
	b.cmd = cmd
	done := make(chan struct{})
	b.done = done
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	for i := 0; i < 50 && b.Running(); i++ {
		for port := range ports {
			conn, err := net.DialTimeout("tcp4", "127.0.0.1:"+strconv.Itoa(port), 100*time.Millisecond)
			if err == nil {
				conn.Close()
				delete(ports, port)
			}
		}
		if len(ports) == 0 && b.Running() {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	b.Stop()
	return errors.New("awgm-box could not start its local SOCKS5 listeners")
}

// Replace validates before disruption, restores the old config on failure,
// and leaves persistence to the transaction owner through an acknowledged callback.
func (b *Bridge) Replace(updated, previous json.RawMessage, persist func() error) error {
	if configured(updated) {
		if err := b.Check(updated); err != nil {
			return err
		}
	}
	b.Stop()
	var err error
	if configured(updated) {
		err = b.Start(updated)
	}
	if err == nil {
		err = persist()
	}
	if err != nil {
		b.Stop()
		if configured(previous) {
			if rollback := b.Start(previous); rollback != nil {
				return fmt.Errorf("%w; previous awgm-box also failed to restart: %v", err, rollback)
			}
		}
	}
	return err
}

func configured(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

type request struct {
	Action   string
	Config   json.RawMessage
	Previous json.RawMessage
}

type response struct {
	Phase   string `json:"phase"`
	Running bool   `json:"running,omitempty"`
	Error   string `json:"error,omitempty"`
}

// ServeBridge is a private pipe protocol. EOF terminates the child process.
// A replace request can emit a persist phase, followed by its final result.
func ServeBridge(binary string, input io.Reader, output io.Writer) error {
	bridge := &Bridge{binary: binary}
	defer bridge.Stop()
	decoder := json.NewDecoder(input)
	encoder := json.NewEncoder(output)
	for {
		var req request
		if err := decoder.Decode(&req); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		var err error
		reply := response{Phase: "done"}
		switch req.Action {
		case "running":
			reply.Running = bridge.Running()
		case "stop":
			bridge.Stop()
		case "start":
			err = bridge.Start(req.Config)
		case "check":
			err = bridge.Check(req.Config)
		case "replace":
			err = bridge.Replace(req.Config, req.Previous, func() error {
				if err := encoder.Encode(response{Phase: "persist"}); err != nil {
					return err
				}
				var ack struct {
					OK    bool
					Error string
				}
				if err := decoder.Decode(&ack); err != nil {
					return err
				}
				if !ack.OK {
					return errors.New(ack.Error)
				}
				return nil
			})
		default:
			err = errors.New("unknown awgm-box operation")
		}
		if err != nil {
			reply.Error = err.Error()
		}
		if err := encoder.Encode(reply); err != nil {
			return err
		}
	}
}

import test from 'node:test';
import assert from 'node:assert/strict';
import {mkdtemp, readFile, writeFile, rm} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {spawn} from 'node:child_process';
import {once} from 'node:events';

test('watcher backs off crashes and reloads a changed configuration during the wait', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'mita-watcher-'));
  let child;
  try {
    const script = (await readFile(new URL('../hysteria/watch.sh', import.meta.url), 'utf8'))
      .replace('/hysteria-config/hysteria2.yaml', dir + '/config')
      .replace('/run/hysteria2/generation', dir + '/generation')
      .replace('/proc/sys/kernel/random/uuid', dir + '/clock');
    await writeFile(join(dir, 'watch'), script);
    await writeFile(join(dir, 'config'), 'first');
    await writeFile(join(dir, 'clock'), '0');
    for (const [command, body] of Object.entries({
      date: 'cat clock',
      hysteria: 'cat clock >> launches',
      sleep: '/bin/sleep 0.1; n=$(( $(cat clock) + 2 )); echo "$n" > next; mv next clock; case "$n" in 12) echo changed > config;; 20) kill -TERM "$PPID";; esac',
    })) await writeFile(join(dir, command), '#!/bin/sh\n' + body + '\n', {mode: 0o700});
    child = spawn('sh', ['watch'], {cwd: dir, env: {...process.env, PATH: dir + ':' + process.env.PATH}, timeout: 8000});
    const [code] = await once(child, 'exit');
    assert.equal(code, 0);
    const launches = (await readFile(join(dir,'launches'),'utf8')).trim().split(/\s+/).map(Number);
    assert.ok(launches.length >= 4 && launches.length <= 5, JSON.stringify(launches));
    assert.ok(launches.some(n => n === 12 || n === 14));
  } finally {
    child?.kill();
    await rm(dir, {recursive:true,force:true});
  }
});

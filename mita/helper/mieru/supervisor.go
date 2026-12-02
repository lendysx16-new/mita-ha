package mieru

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"mita/helper/proc"
	"mita/helper/py"
	"mita/helper/store"
)

type Supervisor struct {
	Root   string
	Binary string
	mu     sync.Mutex
	cmd    *exec.Cmd
	done   chan struct{}
}

func (s *Supervisor) environment() []string {
	env := os.Environ()
	values := map[string]string{
		"MITA_CONFIG_JSON_FILE": filepath.Join(s.Root, "mita-server.json"),
		"MITA_LOG_NO_TIMESTAMP": "true",
		"MITA_UDS_PATH":         filepath.Join(s.Root, "mita.sock"),
		"MITA_INSECURE_UDS":     "1",
	}
	filtered := env[:0]
	for _, value := range env {
		key, _, _ := strings.Cut(value, "=")
		if _, ok := values[key]; !ok {
			filtered = append(filtered, value)
		}
	}
	for key, value := range values {
		filtered = append(filtered, key+"="+value)
	}
	return filtered
}

func (s *Supervisor) command(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, s.Binary, args...)
	cmd.Env = s.environment()
	return cmd.Run()
}

func (s *Supervisor) alive() bool {
	if s.cmd == nil {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

func (s *Supervisor) recordApplied() error {
	raw, err := store.Read(filepath.Join(s.Root, "mita-server.json"), nil, true)
	if err != nil {
		return err
	}
	config := decodeObject(raw)
	if config == nil {
		return errors.New("invalid Mieru configuration")
	}
	egress := config["egress"]
	active := py.Truthy(egress)
	if !active {
		egress = json.RawMessage("{}")
	}
	value, err := py.ParseValue(egress)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(py.DumpsSorted(value))
	return store.Write(filepath.Join(s.Root, "mita-applied-outbounds.json"), rawValue(map[string]any{
		"egress": hex.EncodeToString(digest[:]), "router": active,
	}))
}

func (s *Supervisor) start(ctx context.Context) error {
	if s.alive() {
		return errors.New("Mieru is already running")
	}
	file, err := os.OpenFile(filepath.Join(s.Root, "mita.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	cmd := exec.Command(s.Binary, "run")
	cmd.Env = s.environment()
	cmd.Stdout, cmd.Stderr = file, file
	cmd.SysProcAttr = proc.DieWithParent()
	err = cmd.Start()
	file.Close()
	if err != nil {
		return err
	}
	done := make(chan struct{})
	s.cmd, s.done = cmd, done
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	ready, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		if !s.alive() {
			return errors.New("Mieru exited before becoming ready")
		}
		probe, stop := context.WithTimeout(ready, 2*time.Second)
		err := s.command(probe, "get", "users")
		stop()
		if err == nil && s.alive() {
			return s.recordApplied()
		}
		select {
		case <-ready.Done():
			return errors.New("Mieru did not become ready")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (s *Supervisor) stop() {
	if s.cmd == nil {
		return
	}
	if s.alive() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.command(ctx, "stop")
		cancel()
		select {
		case <-s.done:
		case <-time.After(3 * time.Second):
			_ = s.cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-s.done:
			case <-time.After(3 * time.Second):
				_ = s.cmd.Process.Kill()
				<-s.done
			}
		}
	}
	s.cmd = nil
}

func (s *Supervisor) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	line, err := bufio.NewReader(io.LimitReader(conn, 128)).ReadString('\n')
	result := map[string]any{"ok": false, "error": "unsupported command"}
	if err == nil && strings.TrimSpace(line) == "restart" {
		s.mu.Lock()
		if ctx.Err() == nil {
			s.stop()
			if err := s.start(ctx); err != nil {
				result["error"] = "Mieru failed to restart"
			} else {
				result = map[string]any{"ok": true}
			}
		}
		s.mu.Unlock()
	}
	_ = json.NewEncoder(conn).Encode(result)
}

func prepareState(root, state string) error {
	metrics := filepath.Join(root, "mita-state")
	if err := os.MkdirAll(metrics, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(state)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(state)
			resolved, resolveErr := filepath.EvalSymlinks(metrics)
			if err != nil || resolveErr != nil || target != resolved {
				return errors.New("unexpected Mieru state symlink")
			}
			return nil
		}
		if !info.IsDir() {
			return errors.New("unexpected Mieru state path")
		}
		files, err := os.ReadDir(state)
		if err != nil || len(files) != 0 {
			return errors.New("unexpected nonempty Mieru state directory")
		}
		if err := os.Remove(state); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(state), 0755); err != nil {
		return err
	}
	return os.Symlink(metrics, state)
}

func (s *Supervisor) Run(ctx context.Context, state string) error {
	if err := prepareState(s.Root, state); err != nil {
		return err
	}
	path := filepath.Join(s.Root, "mita-control.sock")
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return errors.New("Mieru control path is not a socket")
		}
		probe, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			probe.Close()
			return errors.New("Mieru supervisor already running")
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		_ = listener.Close()
		s.mu.Lock()
		s.stop()
		s.mu.Unlock()
	}()
	if err := s.start(ctx); err != nil {
		return err
	}
	failed := make(chan error, 1)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				failed <- err
				return
			}
			go s.handle(ctx, conn)
		}
	}()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failed:
			return fmt.Errorf("Mieru control service: %w", err)
		case <-ticker.C:
			s.mu.Lock()
			running := s.alive()
			s.mu.Unlock()
			if !running {
				return errors.New("Mieru exited unexpectedly")
			}
		}
	}
}

package outbound

import (
	"bytes"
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
	"sync"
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
	cmd.Stdin = bytes.NewReader(config)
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

type restartState struct {
	desired json.RawMessage
	next    time.Time
	delay   time.Duration
}

func (s *restartState) set(config json.RawMessage) {
	s.desired = append(json.RawMessage(nil), config...)
	s.next = time.Time{}
	s.delay = time.Second
}

func (s *restartState) tick(now time.Time, running bool, start func(json.RawMessage) error) {
	if !configured(s.desired) {
		return
	}
	if running {
		s.delay = time.Second
		s.next = time.Time{}
		return
	}
	if now.Before(s.next) {
		return
	}
	if err := start(s.desired); err != nil {
		s.delay = min(max(s.delay, time.Second)*2, time.Minute)
		s.next = time.Now().Add(s.delay)
		fmt.Fprintf(os.Stderr, "[web] awgm-box unavailable; retrying in %s\n", s.delay)
		return
	}
	s.delay = time.Second
	s.next = time.Time{}
	fmt.Fprintln(os.Stderr, "[web] awgm-box restarted")
}

func ServeBridge(binary string, input io.Reader, output io.Writer) error {
	bridge := &Bridge{binary: binary}
	var mu sync.Mutex
	state := restartState{delay: time.Second}
	supervised := os.Getenv("MITA_AWGM_SUPERVISE") == "1"
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case now := <-ticker.C:
				mu.Lock()
				if supervised {
					state.tick(now, bridge.Running(), bridge.Start)
				}
				mu.Unlock()
			}
		}
	}()
	defer func() {
		close(stop)
		<-done
		bridge.Stop()
	}()
	decoder := json.NewDecoder(input)
	encoder := json.NewEncoder(output)
	handle := func(req request) error {
		mu.Lock()
		defer mu.Unlock()
		var err error
		reply := response{Phase: "done"}
		switch req.Action {
		case "running":
			reply.Running = bridge.Running()
		case "supervise":
			supervised = true
			state.set(req.Config)
		case "stop":
			state.set(nil)
			bridge.Stop()
		case "start":
			err = bridge.Start(req.Config)
			if err == nil && supervised {
				state.set(req.Config)
			}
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
			if supervised {
				if err == nil {
					state.set(req.Config)
				} else if !configured(state.desired) {
					state.set(req.Previous)
				}
			}
		default:
			err = errors.New("unknown awgm-box operation")
		}
		if err != nil {
			reply.Error = err.Error()
		}
		return encoder.Encode(reply)
	}
	for {
		var req request
		if err := decoder.Decode(&req); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if err := handle(req); err != nil {
			return err
		}
	}
}

func NewBridge(binary string) *Bridge {
	return &Bridge{binary: binary}
}

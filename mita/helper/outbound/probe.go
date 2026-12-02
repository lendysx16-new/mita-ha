package outbound

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"mita/helper/errs"
)

type ProbeEntry struct {
	Port     int
	Password string
}

type ProbeRequest struct {
	Entry   ProbeEntry
	Timeout float64
	URL     string
}

type ProbeResult struct {
	OK        bool   `json:"ok"`
	LatencyMS *int64 `json:"latency_ms"`
	Error     string `json:"error"`
	CheckedAt string `json:"checked_at"`
}

var probeSOCKSErrors = map[byte]string{
	1: "the outbound failed to connect", 2: "the connection was not allowed",
	3: "the network is unreachable through the outbound", 4: "the host is unreachable through the outbound",
	5: "the connection was refused", 6: "the outbound timed out", 7: "the command is not supported",
	8: "the address type is not supported",
}

func probeDial(ctx context.Context, entry ProbeEntry, host string, port int) (net.Conn, error) {
	if len(host) > 255 || len(entry.Password) > 255 || len(host) == 0 {
		return nil, errors.New("invalid SOCKS5 host or credentials")
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(entry.Port)))
	if err != nil {
		return nil, errors.New("awgm-box is not listening for this outbound")
	}
	ok := false
	defer func() {
		if !ok {
			conn.Close()
		}
	}()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	reply := make([]byte, 4)
	if _, err := conn.Write([]byte{5, 1, 2}); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(conn, reply[:2]); err != nil {
		return nil, err
	}
	if reply[0] != 5 || reply[1] != 2 {
		return nil, errors.New("awgm-box refused the local SOCKS5 login")
	}
	login := append([]byte{1, 4, 'm', 'i', 't', 'a', byte(len(entry.Password))}, entry.Password...)
	if _, err := conn.Write(login); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(conn, reply[:2]); err != nil {
		return nil, err
	}
	if reply[1] != 0 {
		return nil, errors.New("awgm-box rejected the local SOCKS5 credentials")
	}
	request := append([]byte{5, 1, 0, 3, byte(len(host))}, host...)
	request = binary.BigEndian.AppendUint16(request, uint16(port))
	if _, err := conn.Write(request); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(conn, reply); err != nil {
		return nil, err
	}
	if reply[1] != 0 {
		if message, exists := probeSOCKSErrors[reply[1]]; exists {
			return nil, errors.New(message)
		}
		return nil, fmt.Errorf("SOCKS5 error %d", reply[1])
	}
	var length int
	switch reply[3] {
	case 1:
		length = 4
	case 4:
		length = 16
	case 3:
		if _, err := io.ReadFull(conn, reply[:1]); err != nil {
			return nil, err
		}
		length = int(reply[0])
	default:
		return nil, errors.New("invalid SOCKS5 address type")
	}
	if _, err := io.CopyN(io.Discard, conn, int64(length+2)); err != nil {
		return nil, err
	}
	ok = true
	return conn, nil
}

func Probe(req ProbeRequest) (ProbeResult, error) {
	target, err := url.Parse(req.URL)
	if err != nil || target.Hostname() == "" || (target.Scheme != "https" && target.Scheme != "http") {
		return ProbeResult{}, errs.Invalidf("outbound probe URL must be an http(s) URL")
	}
	port := 80
	if target.Scheme == "https" {
		port = 443
	}
	if target.Port() != "" {
		port, err = strconv.Atoi(target.Port())
		if err != nil || port < 1 || port > 65535 {
			return ProbeResult{}, errs.Invalidf("invalid probe port")
		}
	}
	if req.Timeout <= 0 || req.Timeout > 120 || math.IsNaN(req.Timeout) {
		return ProbeResult{}, errs.Invalidf("invalid probe timeout")
	}
	started := time.Now()
	result := ProbeResult{CheckedAt: started.UTC().Format("2006-01-02T15:04:05.000000Z")}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(req.Timeout*float64(time.Second)))
	defer cancel()
	failure := func(err error) (ProbeResult, error) {
		var timeout net.Error
		switch {
		case errors.As(err, &timeout) && timeout.Timeout():
			result.Error = fmt.Sprintf("no answer within %g s", req.Timeout)
		case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
			result.Error = "awgm-box closed the connection"
		default:
			result.Error = err.Error()
		}
		return result, nil
	}
	conn, err := probeDial(ctx, req.Entry, target.Hostname(), port)
	if err != nil {
		return failure(err)
	}
	defer conn.Close()
	if target.Scheme == "https" {
		stream := tls.Client(conn, &tls.Config{ServerName: target.Hostname(), MinVersion: tls.VersionTLS12})
		if err := stream.HandshakeContext(ctx); err != nil {
			return failure(fmt.Errorf("TLS to the probe URL failed (%w)", err))
		}
		conn = stream
	}
	path := target.RequestURI()
	if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nUser-Agent: mita-outbound-check\r\nConnection: close\r\n\r\n", path, target.Hostname()); err != nil {
		return failure(err)
	}
	reader := bufio.NewReaderSize(conn, 1024)
	line, err := reader.ReadSlice('\n')
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, bufio.ErrBufferFull) {
			return failure(errors.New("the probe got no HTTP response"))
		}
		return failure(err)
	}
	parts := strings.Fields(string(line))
	if len(parts) < 2 {
		return failure(errors.New("the probe got no HTTP response"))
	}
	status, err := strconv.Atoi(parts[1])
	if err != nil {
		return failure(errors.New("the probe got no HTTP response"))
	}
	if status < 200 || status >= 400 {
		return failure(fmt.Errorf("the probe URL answered HTTP %s", parts[1]))
	}
	latency := int64(math.RoundToEven(float64(time.Since(started)) / float64(time.Millisecond)))
	result.OK, result.LatencyMS = true, &latency
	return result, nil
}

func init() {
	Commands["outbound-probe"] = func(raw json.RawMessage) (any, error) {
		var req ProbeRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Probe(req)
	}
}

package notify

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"
)

var socksReplyErrors = map[byte]string{
	1: "the outbound failed",
	2: "the outbound refused the connection by rule",
	3: "the network is unreachable through the outbound",
	4: "the host is unreachable through the outbound",
	5: "the connection was refused through the outbound",
	6: "the outbound connection timed out",
	7: "awgm-box does not support this SOCKS5 command",
	8: "awgm-box does not support this address type",
}

func dialOutbound(ctx context.Context, via *outbound, address string) (net.Conn, error) {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid port %q", portText)
	}
	if len(host) > 255 || len(via.Password) > 255 {
		return nil, errors.New("SOCKS5 host or password is too long")
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(via.Port)))
	if err != nil {
		return nil, errors.New("awgm-box is not listening for this outbound")
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}
	if err := socksHandshake(conn, via.Password, host, port); err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

func socksHandshake(conn net.Conn, password, host string, port int) error {
	reply := make([]byte, 4)
	if _, err := conn.Write([]byte{5, 1, 2}); err != nil {
		return err
	}
	if _, err := io.ReadFull(conn, reply[:2]); err != nil || reply[0] != 5 || reply[1] != 2 {
		return errors.New("awgm-box refused the local SOCKS5 login")
	}
	login := []byte{1, 4, 'm', 'i', 't', 'a', byte(len(password))}
	if _, err := conn.Write(append(login, password...)); err != nil {
		return err
	}
	if _, err := io.ReadFull(conn, reply[:2]); err != nil || reply[1] != 0 {
		return errors.New("awgm-box rejected the local SOCKS5 credentials")
	}
	connect := append([]byte{5, 1, 0, 3, byte(len(host))}, host...)
	connect = binary.BigEndian.AppendUint16(connect, uint16(port))
	if _, err := conn.Write(connect); err != nil {
		return err
	}
	if _, err := io.ReadFull(conn, reply); err != nil {
		return err
	}
	if reply[1] != 0 {
		if message, ok := socksReplyErrors[reply[1]]; ok {
			return errors.New(message)
		}
		return fmt.Errorf("SOCKS5 error %d", reply[1])
	}
	var skip int
	switch reply[3] {
	case 1:
		skip = 4
	case 4:
		skip = 16
	default:
		length := make([]byte, 1)
		if _, err := io.ReadFull(conn, length); err != nil {
			return err
		}
		skip = int(length[0])
	}
	_, err := io.ReadFull(conn, make([]byte, skip+2))
	return err
}

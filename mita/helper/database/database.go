package database

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"mita/helper/errs"
	"mita/helper/py"
)

var dsnField = regexp.MustCompile("\\w+")
var word = regexp.MustCompile("^(TRACE|DEBUG|INFO|WARNING|WARN|ERROR|FATAL)")

func DSNParams(dsn string) (map[string]string, error) {
	dsn = py.Strip(dsn)
	params := map[string]string{}
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return nil, errs.Invalidf("invalid PostgreSQL connection string")
		}
		params["host"], params["port"] = u.Hostname(), u.Port()
		for key, values := range u.Query() {
			for _, value := range values {
				if value != "" {
					params[key] = value
				}
			}
		}
		return params, nil
	}
	for len(dsn) > 0 {
		dsn = strings.TrimLeftFunc(dsn, unicode.IsSpace)
		if dsn == "" {
			break
		}
		match := dsnField.FindStringIndex(dsn)
		if match == nil || match[0] != 0 {
			return nil, errs.Invalidf("invalid PostgreSQL connection string")
		}
		key := dsn[:match[1]]
		dsn = strings.TrimLeftFunc(dsn[match[1]:], unicode.IsSpace)
		if !strings.HasPrefix(dsn, "=") {
			return nil, errs.Invalidf("invalid PostgreSQL connection string")
		}
		dsn = strings.TrimLeftFunc(dsn[1:], unicode.IsSpace)
		value := strings.Builder{}
		quoted := strings.HasPrefix(dsn, "'")
		if quoted {
			dsn = dsn[1:]
		}
		closed := !quoted
		for len(dsn) > 0 {
			ch := dsn[0]
			if quoted && ch == '\'' {
				dsn = dsn[1:]
				closed = true
				break
			}
			if !quoted && (ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r') {
				break
			}
			if ch == '\\' {
				dsn = dsn[1:]
				if len(dsn) == 0 {
					return nil, errs.Invalidf("invalid PostgreSQL connection string")
				}
				ch = dsn[0]
			}
			value.WriteByte(ch)
			dsn = dsn[1:]
		}
		if !closed {
			return nil, errs.Invalidf("invalid PostgreSQL connection string")
		}
		params[key] = value.String()
	}
	return params, nil
}

func ForwardTarget(dsn string) ([]any, error) {
	params, err := DSNParams(dsn)
	if err != nil {
		return nil, err
	}
	host := params["hostaddr"]
	if host == "" {
		host = params["host"]
	}
	host = py.Strip(host)
	if host == "" || strings.Contains(host, ",") || strings.HasPrefix(host, "/") {
		return nil, errs.Invalidf("connecting through an outbound needs one TCP host in the PostgreSQL connection")
	}
	port := 5432
	if value := py.Strip(params["port"]); value != "" {
		port, err = strconv.Atoi(value)
		if err != nil {
			return nil, errs.Invalidf("the PostgreSQL port is not a number")
		}
	}
	if port < 1 || port > 65535 {
		return nil, errs.Invalidf("the PostgreSQL port must be between 1 and 65535")
	}
	return []any{host, port}, nil
}

func LogLevel(line string) any {
	line = strings.ToUpper(py.Strip(line))
	match := word.FindStringIndex(line)
	if match == nil {
		return nil
	}
	level := line[:match[1]]
	if len(line) > match[1] {
		for _, next := range line[match[1]:] {
			if unicode.IsLetter(next) || unicode.IsNumber(next) || next == '_' {
				return nil
			}
			break
		}
	}
	if level == "WARNING" {
		return "WARN"
	}
	return level
}

type Batch struct {
	Offset int64   `json:"offset"`
	Rows   [][]any `json:"rows"`
}

func ReadBatch(path string, offset int64) (Batch, error) {
	if offset < 0 {
		offset = 0
	}
	result := Batch{Offset: offset, Rows: [][]any{}}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return result, err
	}
	if offset > info.Size() {
		offset = 0
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return result, err
	}
	result.Offset = offset
	reader := bufio.NewReader(file)
	var size int64
	for len(result.Rows) < 200 && size < 4*1024*1024 {
		raw, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return result, err
		}
		if len(raw) == 0 {
			break
		}
		size += int64(len(raw))
		result.Offset += int64(len(raw))
		line := strings.TrimRight(strings.ToValidUTF8(raw, "\ufffd"), "\r\n")
		if line != "" {
			result.Rows = append(result.Rows, []any{LogLevel(line), line})
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	return result, nil
}

var Commands = map[string]func(json.RawMessage) (any, error){
	"postgres-forward-target": func(raw json.RawMessage) (any, error) {
		var req struct{ DSN string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return ForwardTarget(req.DSN)
	},
	"postgres-parse-dsn": func(raw json.RawMessage) (any, error) {
		var req struct{ DSN string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return DSNParams(req.DSN)
	},
	"log-level": func(raw json.RawMessage) (any, error) {
		var req struct{ Line string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return LogLevel(req.Line), nil
	},
	"log-read-batch": func(raw json.RawMessage) (any, error) {
		var req struct {
			Path   string
			Offset int64
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return ReadBatch(req.Path, req.Offset)
	},
}

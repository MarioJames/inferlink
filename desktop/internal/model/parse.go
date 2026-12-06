package model

import (
	"errors"
	"strings"
)

// ParseConnectCommand parses a pasted `inferlink connect ...` command line
// (supporting quotes and backslash line continuations) into a ConnectRequest.
func ParseConnectCommand(raw string) (ConnectRequest, error) {
	cleaned := strings.ReplaceAll(raw, "\\\r\n", " ")
	cleaned = strings.ReplaceAll(cleaned, "\\\n", " ")
	tokens, err := splitShellWords(cleaned)
	if err != nil {
		return ConnectRequest{}, err
	}
	if len(tokens) == 0 {
		return ConnectRequest{}, errors.New("命令内容为空")
	}

	// Skip leading binary / subcommand tokens (e.g. "inferlink connect" or "INFERLINK_TOKEN=... inferlink connect").
	i := 0
	var envToken string
	for i < len(tokens) {
		tok := tokens[i]
		if strings.HasPrefix(tok, "INFERLINK_TOKEN=") {
			envToken = strings.TrimPrefix(tok, "INFERLINK_TOKEN=")
			i++
			continue
		}
		if tok == "sudo" || strings.HasSuffix(tok, "/inferlink") || tok == "inferlink" {
			i++
			if i < len(tokens) && tokens[i] == "connect" {
				i++
			}
			break
		}
		if tok == "connect" {
			i++
			break
		}
		break
	}

	req := ConnectRequest{
		Token:  envToken,
		Daemon: true,
	}
	for i < len(tokens) {
		tok := tokens[i]
		i++
		if !strings.HasPrefix(tok, "-") {
			continue
		}
		name, val, hasEq := strings.Cut(tok, "=")
		nextVal := func() (string, error) {
			if hasEq {
				return val, nil
			}
			if i >= len(tokens) {
				return "", errors.New("缺少参数值：" + name)
			}
			v := tokens[i]
			i++
			return v, nil
		}
		switch name {
		case "--server":
			v, err := nextVal()
			if err != nil {
				return ConnectRequest{}, err
			}
			req.Server = v
		case "--token":
			v, err := nextVal()
			if err != nil {
				return ConnectRequest{}, err
			}
			req.Token = v
		case "--upstream":
			v, err := nextVal()
			if err != nil {
				return ConnectRequest{}, err
			}
			req.Upstream = v
		case "--name":
			v, err := nextVal()
			if err != nil {
				return ConnectRequest{}, err
			}
			req.Name = v
		case "--allow-admin-paths":
			if hasEq {
				req.AllowManagementPaths = val == "true" || val == "1"
			} else {
				req.AllowManagementPaths = true
			}
		case "-d", "--daemon":
			req.Daemon = true
		case "--pair-only":
			req.PairOnly = true
			req.Daemon = false
		}
	}

	if req.Server == "" && req.Token == "" && req.Upstream == "" {
		return ConnectRequest{}, errors.New("未识别到 --server、--token 或 --upstream 参数")
	}
	return req, nil
}

func splitShellWords(input string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inToken := false
	var quote byte
	escaped := false

	for i := 0; i < len(input); i++ {
		ch := input[i]
		if escaped {
			cur.WriteByte(ch)
			inToken = true
			escaped = false
			continue
		}
		if quote == '\'' {
			if ch == '\'' {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
			inToken = true
			continue
		}
		if quote == '"' {
			if ch == '\\' && i+1 < len(input) {
				escaped = true
				continue
			}
			if ch == '"' {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
			inToken = true
			continue
		}
		switch ch {
		case '\\':
			escaped = true
			inToken = true
		case '\'', '"':
			quote = ch
			inToken = true
		case ' ', '\t', '\n', '\r':
			if inToken {
				out = append(out, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteByte(ch)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, errors.New("引号未闭合")
	}
	if inToken {
		out = append(out, cur.String())
	}
	return out, nil
}

package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/MarioJames/inferlink/internal/connector"
	"github.com/MarioJames/inferlink/internal/i18n"
	"github.com/MarioJames/inferlink/internal/proto"
)

// jsonContractVersion is the version of docs/cli-json-contract.md implemented
// by this binary. Consumers must refuse versions newer than they understand.
const jsonContractVersion = 1

const (
	codeInvalidArgs     = "INVALID_ARGS"
	codeNotFound        = "NOT_FOUND"
	codeAlreadyRunning  = "ALREADY_RUNNING"
	codePairingRejected = "PAIRING_REJECTED"
	codeUnpairFailed    = "UNPAIR_FAILED"
	codeRevoked         = "REVOKED"
	codeCertInvalid     = "CERT_INVALID"
	codeSystemdFailed   = "SYSTEMD_FAILED"
	codeCommandFailed   = "COMMAND_FAILED"
)

const (
	hintInvalidArgs     = "运行 inferlink <子命令> --help 查看用法"                      // i18n:ignore JSON contract hint
	hintNotFound        = "先运行 inferlink connect 完成配对，或用 inferlink list 查看已有实例" // i18n:ignore JSON contract hint
	hintAlreadyRunning  = "可先运行 inferlink stop <实例>，或使用 inferlink restart"      // i18n:ignore JSON contract hint
	hintPairingRejected = "请让管理端重新生成连接命令"                                       // i18n:ignore JSON contract hint
	hintUnpairFailed    = "证书可能已过期超过 30 天，可加 --local-only 仅清理本地状态"              // i18n:ignore JSON contract hint
	hintRevoked         = "实例已被中继撤销，请让管理端重新生成连接命令"                              // i18n:ignore JSON contract hint
	hintCertInvalid     = "证书可能已过期或无效，请重新配对；自建中继可检查 --ca-file"                  // i18n:ignore JSON contract hint
	hintSystemdFailed   = "请检查 systemctl --user status 与日志后重试"                  // i18n:ignore JSON contract hint
	hintCommandFailed   = "可运行 inferlink doctor <实例> 排查"                        // i18n:ignore JSON contract hint
)

// CLIError is the structured error body used by both the unified envelope and
// per-instance lifecycle failures.
type CLIError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
	Hint      string `json:"hint,omitempty"`
}

// ErrorEnvelope is the single object written to stdout when a --json command
// fails before emitting its command-specific result.
type ErrorEnvelope struct {
	OK    bool      `json:"ok"`
	Error *CLIError `json:"error"`
}

// VersionInfo mirrors `inferlink version --json`.
type VersionInfo struct {
	OK                  bool   `json:"ok"`
	Version             string `json:"version"`
	Commit              string `json:"commit"`
	BuildDate           string `json:"buildDate"`
	OS                  string `json:"os"`
	Arch                string `json:"arch"`
	GoVersion           string `json:"goVersion"`
	JSONContractVersion int    `json:"jsonContractVersion"`
}

// ConnectResult mirrors `inferlink connect --json` after a successful
// --daemon or --pair-only pairing.
type ConnectResult struct {
	OK             bool      `json:"ok"`
	ConnectID      string    `json:"connectId"`
	Name           string    `json:"name,omitempty"`
	Domain         string    `json:"domain,omitempty"`
	Server         string    `json:"server,omitempty"`
	Upstream       string    `json:"upstream,omitempty"`
	Fingerprint    string    `json:"fingerprint,omitempty"`
	StateDir       string    `json:"stateDir"`
	Running        bool      `json:"running"`
	PID            int       `json:"pid,omitempty"`
	SessionsReady  int       `json:"sessionsReady,omitempty"`
	SessionsTarget int       `json:"sessionsTarget,omitempty"`
	LogFile        string    `json:"logFile,omitempty"`
	Error          *CLIError `json:"error,omitempty"`
}

// LifecycleItemResult is one instance's outcome for start/stop/restart.
type LifecycleItemResult struct {
	ConnectID      string    `json:"connectId"`
	Name           string    `json:"name,omitempty"`
	StateDir       string    `json:"stateDir,omitempty"`
	Status         string    `json:"status"`
	PID            int       `json:"pid,omitempty"`
	SessionsReady  int       `json:"sessionsReady,omitempty"`
	SessionsTarget int       `json:"sessionsTarget,omitempty"`
	Unit           string    `json:"unit,omitempty"`
	Message        string    `json:"message,omitempty"`
	Error          *CLIError `json:"error,omitempty"`
}

// LifecycleResult mirrors `inferlink start|stop|restart --json`.
type LifecycleResult struct {
	OK      bool                  `json:"ok"`
	Action  string                `json:"action"`
	Results []LifecycleItemResult `json:"results"`
	Error   *CLIError             `json:"error,omitempty"`
}

// InstallResult mirrors `inferlink install --json`.
type InstallResult struct {
	OK        bool      `json:"ok"`
	ConnectID string    `json:"connectId"`
	StateDir  string    `json:"stateDir,omitempty"`
	Unit      string    `json:"unit,omitempty"`
	UnitPath  string    `json:"unitPath,omitempty"`
	Enabled   bool      `json:"enabled"`
	Error     *CLIError `json:"error,omitempty"`
}

// UninstallResult mirrors `inferlink uninstall --json`.
type UninstallResult struct {
	OK             bool      `json:"ok"`
	ConnectID      string    `json:"connectId"`
	StateDir       string    `json:"stateDir,omitempty"`
	Unit           string    `json:"unit,omitempty"`
	UnitPath       string    `json:"unitPath,omitempty"`
	RemovedUnit    bool      `json:"removedUnit"`
	Purged         bool      `json:"purged"`
	RemoteUnpaired bool      `json:"remoteUnpaired"`
	Error          *CLIError `json:"error,omitempty"`
}

// RemoveResult mirrors `inferlink remove --json`.
type RemoveResult struct {
	OK             bool      `json:"ok"`
	ConnectID      string    `json:"connectId"`
	StateDir       string    `json:"stateDir,omitempty"`
	RemoteUnpaired bool      `json:"remoteUnpaired"`
	LocalOnly      bool      `json:"localOnly"`
	Removed        bool      `json:"removed"`
	Error          *CLIError `json:"error,omitempty"`
}

// cliError attaches a stable contract code and hint to a CLI-side validation
// failure without changing the human-readable message.
type cliError struct {
	code    string
	message string
	hint    string
}

func (e *cliError) Error() string { return e.message }

func newCLIError(code, message, hint string) error {
	return &cliError{code: code, message: message, hint: hint}
}

func invalidArgsError(message string) error {
	return newCLIError(codeInvalidArgs, message, hintInvalidArgs)
}

// targetResolveError translates a missing state root into a stable NOT_FOUND
// message while leaving other resolver errors for the general classifier.
func targetResolveError(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return newCLIError(codeNotFound, i18n.T("cli.not_paired_connect"), hintNotFound)
	}
	return err
}

func currentVersionInfo() VersionInfo {
	return VersionInfo{
		OK:                  true,
		Version:             version,
		Commit:              commit,
		BuildDate:           buildDate,
		OS:                  runtime.GOOS,
		Arch:                runtime.GOARCH,
		GoVersion:           runtime.Version(),
		JSONContractVersion: jsonContractVersion,
	}
}

func connectResultFromStatus(info connector.InstanceStatus) ConnectResult {
	return ConnectResult{
		OK:             true,
		ConnectID:      info.ConnectID,
		Name:           info.Name,
		Domain:         info.Domain,
		Server:         info.Server,
		Upstream:       info.Upstream,
		Fingerprint:    info.Fingerprint,
		StateDir:       info.StateDir,
		Running:        info.Running,
		PID:            info.PID,
		SessionsReady:  info.SessionsReady,
		SessionsTarget: info.SessionsTarget,
		LogFile:        info.LogFile,
	}
}

// classifyCLIError maps an error to the standard code, retryability and hint
// documented in docs/cli-json-contract.md.
func classifyCLIError(err error) *CLIError {
	if err == nil {
		return nil
	}
	result := &CLIError{
		Message:   err.Error(),
		Retryable: connector.ExitCode(err) == 75,
	}
	var withCode *cliError
	if errors.As(err, &withCode) {
		result.Code = withCode.code
		result.Hint = withCode.hint
		return result
	}

	msg := err.Error()
	switch {
	case errors.Is(err, connector.ErrUnpairFailed):
		result.Code, result.Hint = codeUnpairFailed, hintUnpairFailed
	case errors.Is(err, os.ErrNotExist),
		strings.Contains(msg, "尚未配对"),  // i18n:ignore matches the fixed JSON-mode text
		strings.Contains(msg, "未找到实例"): // i18n:ignore matches the fixed JSON-mode text
		result.Code, result.Hint = codeNotFound, hintNotFound
	case errors.Is(err, connector.ErrAlreadyRunning),
		strings.Contains(msg, "已在运行中"),        // i18n:ignore matches the fixed JSON-mode text
		strings.Contains(msg, "已被另一个连接器进程占用"): // i18n:ignore matches the fixed JSON-mode text
		result.Code, result.Hint = codeAlreadyRunning, hintAlreadyRunning
	case strings.Contains(msg, "配对被拒绝"), // i18n:ignore matches the fixed JSON-mode text
		strings.Contains(msg, proto.ErrPairingInvalid),
		strings.Contains(msg, proto.ErrPairingExpired):
		result.Code, result.Hint = codePairingRejected, hintPairingRejected
	case strings.Contains(msg, proto.ErrRevoked),
		strings.Contains(msg, proto.ErrTunnelNotFound):
		result.Code, result.Hint = codeRevoked, hintRevoked
	case strings.Contains(msg, proto.ErrCertInvalid),
		strings.Contains(msg, "证书"): // i18n:ignore matches the fixed JSON-mode text
		result.Code, result.Hint = codeCertInvalid, hintCertInvalid
	case strings.Contains(msg, "systemctl"),
		strings.Contains(msg, "systemd"):
		result.Code, result.Hint = codeSystemdFailed, hintSystemdFailed
	case strings.Contains(msg, "需要有效的 HTTP 或 HTTPS URL"), // i18n:ignore matches the fixed JSON-mode text
		strings.Contains(msg, "不能同时"),                                  // i18n:ignore matches the fixed JSON-mode text
		strings.Contains(msg, "已配对到"),                                  // i18n:ignore matches the fixed JSON-mode text
		strings.Contains(msg, "请指定实例名称"),                               // i18n:ignore matches the fixed JSON-mode text
		strings.Contains(msg, "会话数和并发数必须大于零"),                          // i18n:ignore matches the fixed JSON-mode text
		strings.Contains(msg, "--name") && strings.Contains(msg, "无效"): // i18n:ignore matches the fixed JSON-mode text
		result.Code, result.Hint = codeInvalidArgs, hintInvalidArgs
	default:
		result.Code, result.Hint = codeCommandFailed, hintCommandFailed
	}
	return result
}

func writeJSON(out io.Writer, value any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(value)
}

// emitJSONResult writes a successful command result.
func emitJSONResult(out io.Writer, value any) int {
	if err := writeJSON(out, value); err != nil {
		return 1
	}
	return 0
}

// emitCLIError writes the unified error envelope and returns the command's
// original exit code (1 for permanent errors, 75 for retryable ones).
func emitCLIError(out io.Writer, err error) int {
	_ = writeJSON(out, ErrorEnvelope{OK: false, Error: classifyCLIError(err)})
	return connector.ExitCode(err)
}

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/MarioJames/inferlink/internal/connector"
	"github.com/MarioJames/inferlink/internal/i18n"
	"github.com/MarioJames/inferlink/internal/proto"
)

var (
	version   = "dev"
	commit    = "unknown"
	buildDate = "unknown"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(command(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func command(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) int {
	i18n.Set(cliLanguage(args))
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprint(out, i18n.T("cli.usage"))
		return 0
	}
	if isVersionInvocation(args[0]) {
		if jsonFlagRequested(args[1:]) {
			return emitJSONResult(out, currentVersionInfo())
		}
		fmt.Fprintf(out, "inferlink %s (commit=%s, built=%s, %s/%s, %s)\n",
			version, commit, buildDate, runtime.GOOS, runtime.GOARCH, runtime.Version())
		return 0
	}

	subcommand := args[0]
	switch subcommand {
	case "ls":
		subcommand = "list"
	case "rm":
		subcommand = "remove"
	}
	switch subcommand {
	case "connect", "run", "start", "stop", "restart", "list", "status", "logs", "install", "uninstall", "remove", "doctor":
	default:
		if jsonFlagRequested(args[1:]) {
			return emitCLIError(out, invalidArgsError(i18n.T("cli.unknown_subcommand", args[0])))
		}
		fmt.Fprintf(errOut, "%s\n%s", i18n.T("cli.unknown_subcommand", args[0]), i18n.T("cli.usage"))
		return 1
	}

	jsonRequested := jsonFlagRequested(args[1:])
	log := slog.New(slog.NewTextHandler(errOut, nil))
	defaultRoot, err := connector.DefaultStateRoot()
	if err != nil {
		if jsonRequested {
			return emitCLIError(out, newCLIError(codeCommandFailed, i18n.T("cli.no_default_root_err", err.Error()), hintCommandFailed))
		}
		log.Error(i18n.T("cli.no_default_root"), "error", err)
		return 1
	}

	options := connector.Defaults()
	flags := flag.NewFlagSet(subcommand, flag.ContinueOnError)
	if jsonRequested {
		// Flag errors are reported through the JSON envelope below instead of
		// mixing plain text into stderr.
		flags.SetOutput(io.Discard)
	} else {
		flags.SetOutput(errOut)
	}
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), i18n.T("cli.subcommand_usage", subcommand))
		flags.PrintDefaults()
	}

	var (
		stateRoot  string
		stateDir   string
		daemon     bool
		tokenStdin bool
		logFile    string
		jsonOut    bool
		checkProbe bool
		allTargets bool
		purge      bool
		localOnly  bool
		logLines   int
		logFollow  bool
	)

	flags.StringVar(&stateRoot, "state-root", defaultRoot, i18n.T("flag.state_root"))
	if subcommand != "list" {
		flags.StringVar(&stateDir, "state-dir", "", i18n.T("flag.state_dir"))
	}

	if subcommand == "connect" {
		flags.StringVar(&options.Server, "server", "", i18n.T("flag.server"))
		flags.StringVar(&options.Token, "token", "", i18n.T("flag.token"))
		flags.BoolVar(&tokenStdin, "token-stdin", false, i18n.T("flag.token_stdin"))
		flags.StringVar(&options.Upstream, "upstream", "", i18n.T("flag.upstream"))
		flags.StringVar(&options.Name, "name", "", i18n.T("flag.name"))
		flags.BoolVar(&daemon, "daemon", false, i18n.T("flag.daemon"))
		flags.BoolVar(&daemon, "d", false, i18n.T("flag.same_as", "--daemon"))
		flags.BoolVar(&options.PairOnly, "pair-only", false, i18n.T("flag.pair_only"))
		flags.StringVar(&logFile, "log-file", "", i18n.T("flag.log_file"))
	}
	if subcommand == "run" {
		flags.StringVar(&options.Server, "server", "", i18n.T("flag.run_server"))
		flags.StringVar(&options.Upstream, "upstream", "", i18n.T("flag.run_upstream"))
		flags.StringVar(&options.Name, "name", "", i18n.T("flag.run_name"))
	}
	if subcommand == "connect" || subcommand == "run" {
		flags.IntVar(&options.Sessions, "sessions", options.Sessions, i18n.T("flag.sessions"))
		flags.IntVar(&options.MaxConcurrency, "max-concurrency", options.MaxConcurrency, i18n.T("flag.max_concurrency"))
		flags.DurationVar(&options.QueueTimeout, "queue-timeout", options.QueueTimeout, i18n.T("flag.queue_timeout"))
		flags.DurationVar(&options.ResumeWindow, "resume-window", options.ResumeWindow, i18n.T("flag.resume_window"))
		flags.Var(byteSize{&options.ResumeBuffer}, "resume-buffer", i18n.T("flag.resume_buffer"))
		flags.Var(byteSize{&options.ResumeBufferTotal}, "resume-buffer-total", i18n.T("flag.resume_total"))
		flags.StringVar(&options.CAFile, "ca-file", "", i18n.T("flag.ca_file"))
		flags.StringVar(&options.UpstreamCAFile, "upstream-ca-file", "", i18n.T("flag.upstream_ca"))
		flags.BoolVar(&options.AllowManagementPaths, "allow-admin-paths", false, i18n.T("flag.allow_admin"))
	}
	if subcommand == "start" || subcommand == "restart" {
		flags.StringVar(&logFile, "log-file", "", i18n.T("flag.log_file"))
	}
	if subcommand == "start" || subcommand == "stop" || subcommand == "restart" {
		flags.BoolVar(&allTargets, "all", false, i18n.T("flag.all"))
	}
	if subcommand != "run" && subcommand != "logs" {
		flags.BoolVar(&jsonOut, "json", false, i18n.T("flag.json"))
	}
	if subcommand == "list" || subcommand == "status" {
		flags.BoolVar(&checkProbe, "check", false, i18n.T("flag.check"))
	}
	if subcommand == "uninstall" {
		flags.BoolVar(&purge, "purge", false, i18n.T("flag.purge"))
	}
	if subcommand == "remove" || subcommand == "uninstall" {
		flags.BoolVar(&localOnly, "local-only", false, i18n.T("flag.local_only"))
	}
	if subcommand == "logs" {
		flags.IntVar(&logLines, "lines", 50, i18n.T("flag.lines"))
		flags.IntVar(&logLines, "n", 50, i18n.T("flag.same_as", "--lines"))
		flags.BoolVar(&logFollow, "follow", false, i18n.T("flag.follow"))
		flags.BoolVar(&logFollow, "f", false, i18n.T("flag.same_as", "--follow"))
	}

	for _, arg := range args[1:] {
		if arg == "--help" || arg == "-h" {
			flags.SetOutput(out)
			break
		}
	}
	positionals, err := parseInterspersedFlags(flags, args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		if jsonRequested {
			return emitCLIError(out, newCLIError(codeInvalidArgs, err.Error(), hintInvalidArgs))
		}
		return 1
	}

	explicit := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) {
		explicit[f.Name] = true
	})
	options.ExplicitFlags = explicit

	if jsonOut {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if stateRoot == "" {
		return reportCommandError(invalidArgsError(i18n.T("cli.empty_state_root")), jsonOut, out, log, i18n.T("cli.invalid_state_root"))
	}

	switch subcommand {
	case "list":
		if len(positionals) != 0 {
			return reportCommandError(invalidArgsError(i18n.T("cli.no_positionals", "list")), jsonOut, out, log, i18n.T("cli.no_positionals", "list"))
		}
		err = connector.ListWithOptions(ctx, stateRoot, jsonOut, checkProbe, out)

	case "connect":
		if len(positionals) != 0 {
			return reportCommandError(invalidArgsError(i18n.T("cli.no_positionals", "connect")), jsonOut, out, log, i18n.T("cli.no_positionals", "connect"))
		}
		if daemon && options.PairOnly {
			return reportCommandError(invalidArgsError(i18n.T("cli.daemon_pair_only")), jsonOut, out, log, i18n.T("cli.daemon_pair_only"))
		}
		if jsonOut && !daemon && !options.PairOnly {
			return reportCommandError(invalidArgsError(i18n.T("cli.json_needs_mode")), true, out, log, "")
		}
		if err = resolveConnectToken(&options, tokenStdin, in); err != nil {
			return reportCommandError(invalidArgsError(i18n.T("cli.token_read_failed_err", err.Error())), jsonOut, out, log, i18n.T("cli.token_read_failed"), "error", err)
		}
		if options.Server == "" || options.Token == "" || options.Upstream == "" {
			return reportCommandError(invalidArgsError(i18n.T("cli.connect_required")), jsonOut, out, log, i18n.T("cli.connect_required"))
		}
		token, parseErr := proto.ParseToken(options.Token)
		if parseErr != nil {
			return reportCommandError(invalidArgsError(i18n.T("cli.token_invalid_err", parseErr.Error())), jsonOut, out, log, i18n.T("cli.token_invalid"), "error", parseErr)
		}
		dir, resolveErr := connector.ResolveConnectDir(stateRoot, stateDir, token.ConnectID, options.Name)
		if resolveErr != nil {
			return reportCommandError(invalidArgsError(i18n.T("cli.no_instance_dir_err", resolveErr.Error())), jsonOut, out, log, i18n.T("cli.no_instance_dir"), "error", resolveErr)
		}
		options.StateDir = dir
		if jsonOut {
			runOut := io.Discard
			runLog := slog.New(slog.NewTextHandler(io.Discard, nil))
			if daemon {
				pairOpts := options
				pairOpts.PairOnly = true
				if err = connector.Run(ctx, pairOpts, true, runOut, runLog); err == nil {
					err = connector.StartDaemon(ctx, options.StateDir, logFile, runOut)
				}
			} else {
				err = connector.Run(ctx, options, true, runOut, runLog)
			}
			if err == nil {
				info, inspectErr := connector.Inspect(ctx, options.StateDir, false)
				if inspectErr != nil {
					return reportCommandError(i18n.Errorf("cli.connected_no_status", inspectErr), true, out, log, "")
				}
				return emitJSONResult(out, connectResultFromStatus(info))
			}
		} else if daemon {
			pairOpts := options
			pairOpts.PairOnly = true
			if err = connector.Run(ctx, pairOpts, true, out, log); err == nil {
				err = connector.StartDaemon(ctx, options.StateDir, logFile, out)
			}
			if err == nil {
				err = offerAutostart(ctx, options.StateDir, logFile, out, errOut)
			}
		} else {
			err = connector.Run(ctx, options, true, out, log)
		}

	case "run":
		target, targetErr := singleTarget(positionals)
		if targetErr != nil {
			return reportCommandError(targetErr, false, out, log, targetErr.Error())
		}
		dir, resolveErr := connector.ResolveTarget(stateRoot, stateDir, target)
		if resolveErr != nil {
			if errors.Is(resolveErr, os.ErrNotExist) {
				return reportCommandError(targetResolveError(resolveErr), false, out, log, i18n.T("cli.not_paired_connect"))
			}
			return reportCommandError(resolveErr, false, out, log, i18n.T("cli.locate_failed"), "error", resolveErr)
		}
		options.StateDir = dir
		err = runInstance(ctx, options, out, errOut)

	case "start", "stop", "restart":
		if jsonOut {
			result, runErrs, fatalErr := runLifecycleJSON(ctx, subcommand, stateRoot, stateDir, positionals, allTargets, logFile)
			if fatalErr != nil {
				return emitCLIError(out, fatalErr)
			}
			result.OK = len(runErrs) == 0
			if !result.OK && !allTargets {
				return emitCLIError(out, runErrs[0])
			}
			if writeErr := writeJSON(out, result); writeErr != nil {
				return 1
			}
			if !result.OK {
				return 1
			}
			return 0
		}
		switch subcommand {
		case "start":
			err = runLifecycleTarget(ctx, stateRoot, stateDir, positionals, allTargets, func(dir string) error {
				return connector.StartDaemon(ctx, dir, logFile, out)
			})
		case "stop":
			err = runLifecycleTarget(ctx, stateRoot, stateDir, positionals, allTargets, func(dir string) error {
				return connector.Stop(ctx, dir, out, errOut)
			})
		case "restart":
			err = runLifecycleTarget(ctx, stateRoot, stateDir, positionals, allTargets, func(dir string) error {
				return connector.Restart(ctx, dir, logFile, out, errOut)
			})
		}

	case "status":
		target, targetErr := singleTarget(positionals)
		if targetErr != nil {
			return reportCommandError(targetErr, jsonOut, out, log, targetErr.Error())
		}
		dir, resolveErr := connector.ResolveTarget(stateRoot, stateDir, target)
		if resolveErr != nil {
			if errors.Is(resolveErr, os.ErrNotExist) && target == "" {
				if jsonOut {
					fmt.Fprintln(out, `{"paired":false}`)
				} else {
					fmt.Fprintln(out, i18n.T("status.unpaired"))
				}
				return 0
			}
			return reportCommandError(targetResolveError(resolveErr), jsonOut, out, log, i18n.T("cli.locate_failed"), "error", resolveErr)
		}
		err = connector.StatusWithOptions(ctx, dir, jsonOut, checkProbe, out)

	case "logs":
		target, targetErr := singleTarget(positionals)
		if targetErr != nil {
			return reportCommandError(targetErr, false, out, log, targetErr.Error())
		}
		dir, resolveErr := connector.ResolveTarget(stateRoot, stateDir, target)
		if resolveErr != nil {
			if errors.Is(resolveErr, os.ErrNotExist) {
				return reportCommandError(targetResolveError(resolveErr), false, out, log, i18n.T("cli.not_paired"))
			}
			return reportCommandError(resolveErr, false, out, log, i18n.T("cli.locate_failed"), "error", resolveErr)
		}
		err = connector.Logs(ctx, dir, logLines, logFollow, out, errOut)

	case "install":
		target, targetErr := singleTarget(positionals)
		if targetErr != nil {
			return reportCommandError(targetErr, jsonOut, out, log, targetErr.Error())
		}
		dir, resolveErr := connector.ResolveTarget(stateRoot, stateDir, target)
		if resolveErr != nil {
			if errors.Is(resolveErr, os.ErrNotExist) {
				return reportCommandError(targetResolveError(resolveErr), jsonOut, out, log, i18n.T("cli.not_paired_connect"))
			}
			return reportCommandError(resolveErr, jsonOut, out, log, i18n.T("cli.locate_failed"), "error", resolveErr)
		}
		if jsonOut {
			outcome, installErr := connector.InstallWithOutcome(ctx, dir, io.Discard, io.Discard)
			if installErr != nil {
				return emitCLIError(out, installErr)
			}
			return emitJSONResult(out, InstallResult{
				OK:        true,
				ConnectID: outcome.ConnectID,
				StateDir:  outcome.StateDir,
				Unit:      outcome.Unit,
				UnitPath:  outcome.UnitPath,
				Enabled:   outcome.Enabled,
			})
		}
		err = connector.Install(ctx, dir, out, errOut)

	case "uninstall":
		target, targetErr := singleTarget(positionals)
		if targetErr != nil {
			return reportCommandError(targetErr, jsonOut, out, log, targetErr.Error())
		}
		dir, resolveErr := connector.ResolveTarget(stateRoot, stateDir, target)
		if resolveErr != nil {
			if errors.Is(resolveErr, os.ErrNotExist) {
				return reportCommandError(targetResolveError(resolveErr), jsonOut, out, log, i18n.T("cli.not_paired"))
			}
			return reportCommandError(resolveErr, jsonOut, out, log, i18n.T("cli.locate_failed"), "error", resolveErr)
		}
		if jsonOut {
			outcome, uninstallErr := connector.UninstallWithOutcome(ctx, dir, purge, localOnly, io.Discard, io.Discard)
			if uninstallErr != nil {
				return emitCLIError(out, uninstallErr)
			}
			return emitJSONResult(out, UninstallResult{
				OK:             true,
				ConnectID:      outcome.ConnectID,
				StateDir:       outcome.StateDir,
				Unit:           outcome.Unit,
				UnitPath:       outcome.UnitPath,
				RemovedUnit:    outcome.RemovedUnit,
				Purged:         outcome.Purged,
				RemoteUnpaired: outcome.RemoteUnpaired,
			})
		}
		err = connector.Uninstall(ctx, dir, purge, localOnly, out, errOut)

	case "remove":
		target, targetErr := singleTarget(positionals)
		if targetErr != nil {
			return reportCommandError(targetErr, jsonOut, out, log, targetErr.Error())
		}
		dir, resolveErr := connector.ResolveTarget(stateRoot, stateDir, target)
		if resolveErr != nil {
			if errors.Is(resolveErr, os.ErrNotExist) {
				return reportCommandError(targetResolveError(resolveErr), jsonOut, out, log, i18n.T("cli.not_paired"))
			}
			return reportCommandError(resolveErr, jsonOut, out, log, i18n.T("cli.locate_failed"), "error", resolveErr)
		}
		if jsonOut {
			outcome, removeErr := connector.RemoveWithOutcome(ctx, dir, localOnly, io.Discard, io.Discard)
			if removeErr != nil {
				return emitCLIError(out, removeErr)
			}
			return emitJSONResult(out, RemoveResult{
				OK:             true,
				ConnectID:      outcome.ConnectID,
				StateDir:       outcome.StateDir,
				RemoteUnpaired: outcome.RemoteUnpaired,
				LocalOnly:      outcome.LocalOnly,
				Removed:        outcome.Removed,
			})
		}
		err = connector.Remove(ctx, dir, localOnly, out, errOut)

	case "doctor":
		target, targetErr := singleTarget(positionals)
		if targetErr != nil {
			return reportCommandError(targetErr, jsonOut, out, log, targetErr.Error())
		}
		dir, resolveErr := connector.ResolveTarget(stateRoot, stateDir, target)
		if resolveErr != nil {
			if errors.Is(resolveErr, os.ErrNotExist) {
				return reportCommandError(targetResolveError(resolveErr), jsonOut, out, log, i18n.T("cli.not_paired"))
			}
			return reportCommandError(resolveErr, jsonOut, out, log, i18n.T("cli.locate_failed"), "error", resolveErr)
		}
		err = connector.Doctor(ctx, dir, jsonOut, out)
		if jsonOut {
			// Doctor always emits its full report, even when it finds failures.
			// Do not append a second JSON document or plain-text log line.
			if err != nil {
				return connector.ExitCode(err)
			}
			return 0
		}
	}

	if err != nil {
		if jsonOut {
			return emitCLIError(out, err)
		}
		log.Error(i18n.T("cli.command_failed"), "error", err)
	}
	return connector.ExitCode(err)
}

// reportCommandError emits the JSON error envelope in --json mode, or the
// command's original plain-text log line otherwise.
func reportCommandError(err error, jsonOut bool, out io.Writer, log *slog.Logger, plainMessage string, plainArgs ...any) int {
	if jsonOut {
		return emitCLIError(out, err)
	}
	log.Error(plainMessage, plainArgs...)
	return connector.ExitCode(err)
}

// runLifecycleJSON executes start/stop/restart for one target or all instances
// without mixing any connector text into stdout, and returns one structured
// result per attempted instance.
func runLifecycleJSON(ctx context.Context, action, stateRoot, stateDir string, positionals []string, all bool, logFile string) (LifecycleResult, []error, error) {
	result := LifecycleResult{Action: action, Results: []LifecycleItemResult{}}
	var dirs []string
	if all {
		if len(positionals) != 0 || stateDir != "" {
			return result, nil, invalidArgsError(i18n.T("cli.all_conflict"))
		}
		refs, err := connector.DiscoverInstances(stateRoot)
		if err != nil {
			return result, nil, err
		}
		if len(refs) == 0 {
			return result, nil, newCLIError(codeNotFound, i18n.T("cli.no_instances"), hintNotFound)
		}
		for _, ref := range refs {
			dirs = append(dirs, ref.Dir)
		}
	} else {
		if len(positionals) > 1 {
			return result, nil, invalidArgsError(i18n.T("cli.one_instance_max"))
		}
		target := ""
		if len(positionals) == 1 {
			target = positionals[0]
		}
		dir, err := connector.ResolveTarget(stateRoot, stateDir, target)
		if err != nil {
			return result, nil, targetResolveError(err)
		}
		dirs = append(dirs, dir)
	}

	var runErrs []error
	for _, dir := range dirs {
		item := LifecycleItemResult{StateDir: dir}
		before, inspectErr := connector.Inspect(ctx, dir, false)
		if inspectErr == nil {
			item.ConnectID = before.ConnectID
			item.Name = before.Name
			item.StateDir = before.StateDir
			item.Unit = before.SystemdUnit
		}
		var opErr error
		switch action {
		case "start":
			opErr = connector.StartDaemon(ctx, dir, logFile, io.Discard)
		case "stop":
			opErr = connector.Stop(ctx, dir, io.Discard, io.Discard)
		case "restart":
			opErr = connector.Restart(ctx, dir, logFile, io.Discard, io.Discard)
		}
		if opErr != nil {
			item.Status = "failed"
			item.Error = classifyCLIError(opErr)
			result.Results = append(result.Results, item)
			runErrs = append(runErrs, opErr)
			continue
		}
		if after, err := connector.Inspect(ctx, dir, false); err == nil {
			item.ConnectID = after.ConnectID
			item.Name = after.Name
			item.StateDir = after.StateDir
			item.PID = after.PID
			item.SessionsReady = after.SessionsReady
			item.SessionsTarget = after.SessionsTarget
			if after.SystemdUnit != "" {
				item.Unit = after.SystemdUnit
			}
		}
		switch action {
		case "start":
			item.Status = "started"
			item.Message = "已在后台启动" // i18n:ignore JSON contract text, see docs/cli-json-contract.md
		case "stop":
			item.Status = "stopped"
			if before.Running {
				item.Message = "已停止" // i18n:ignore JSON contract text
			} else {
				item.Message = "未运行" // i18n:ignore JSON contract text
			}
		case "restart":
			item.Status = "restarted"
			item.Message = "已重启" // i18n:ignore JSON contract text
		}
		result.Results = append(result.Results, item)
	}
	return result, runErrs, nil
}

func runInstance(ctx context.Context, options connector.Options, out, errOut io.Writer) error {
	daemonChild := os.Getenv("INFERLINK_DAEMON_CHILD") == "1"
	readyFD, _ := strconv.Atoi(os.Getenv("INFERLINK_READY_FD"))
	customLog := os.Getenv("INFERLINK_LOG_FILE")
	_ = os.Unsetenv("INFERLINK_READY_FD")

	runOut := out
	logSink := errOut
	if daemonChild {
		rot, logPath, err := connector.OpenDaemonLog(options.StateDir, customLog)
		if err != nil {
			if readyFD > 0 {
				connector.WriteReadyMessage(readyFD, connector.ReadyMessage{OK: false, Error: err.Error(), ExitCode: 1})
			}
			return err
		}
		defer rot.Close()
		runOut = rot
		logSink = rot
		options.LogFile = logPath
		options.Mode = "daemon"
	}

	var sentReady atomic.Bool
	if readyFD > 0 {
		options.OnReady = func(info connector.RuntimeInfo) {
			if sentReady.CompareAndSwap(false, true) {
				connector.WriteReadyMessage(readyFD, connector.ReadyMessage{
					OK:             true,
					PID:            info.PID,
					ConnectID:      info.ConnectID,
					Name:           info.Name,
					SessionsReady:  info.SessionsReady,
					SessionsTarget: info.SessionsTarget,
					LogFile:        info.LogFile,
				})
			}
		}
	}

	log := slog.New(slog.NewTextHandler(logSink, nil))
	err := connector.Run(ctx, options, false, runOut, log)
	if readyFD > 0 && sentReady.CompareAndSwap(false, true) {
		msg := connector.ReadyMessage{OK: err == nil, PID: os.Getpid(), LogFile: options.LogFile}
		if err != nil {
			msg.Error = err.Error()
			msg.ExitCode = connector.ExitCode(err)
		}
		connector.WriteReadyMessage(readyFD, msg)
	}
	return err
}

// cliLanguage selects the terminal language from the environment. JSON output
// is a machine contract, and the background process writes the daemon log or
// the systemd journal, so both keep the original Simplified Chinese text.
func cliLanguage(args []string) i18n.Lang {
	if len(args) > 0 && jsonFlagRequested(args[1:]) {
		return i18n.Hans
	}
	if len(args) > 0 && args[0] == "run" &&
		(os.Getenv("INFERLINK_DAEMON_CHILD") == "1" || os.Getenv("INVOCATION_ID") != "") {
		return i18n.Hans
	}
	return i18n.Detect(os.Getenv)
}

func resolveConnectToken(options *connector.Options, fromStdin bool, in io.Reader) error {
	if options.Token != "" && fromStdin {
		return errors.New(i18n.T("cli.token_conflict"))
	}
	if fromStdin {
		data, err := io.ReadAll(io.LimitReader(in, 4096))
		if err != nil {
			return err
		}
		options.Token = strings.TrimSpace(string(data))
		clear(data)
		if options.Token == "" {
			return errors.New(i18n.T("cli.token_stdin_empty"))
		}
		return nil
	}
	if options.Token == "" {
		if envToken := strings.TrimSpace(os.Getenv("INFERLINK_TOKEN")); envToken != "" {
			options.Token = envToken
			_ = os.Unsetenv("INFERLINK_TOKEN")
		}
	}
	return nil
}

func singleTarget(positionals []string) (string, error) {
	if len(positionals) > 1 {
		return "", invalidArgsError(i18n.T("cli.one_instance_max"))
	}
	if len(positionals) == 1 {
		return positionals[0], nil
	}
	return "", nil
}

func isVersionInvocation(arg string) bool {
	return arg == "--version" || arg == "-v" || arg == "version"
}

// jsonFlagRequested reports whether --json is actually enabled in args, so
// failures before flag parsing can still honor the JSON contract.
func jsonFlagRequested(args []string) bool {
	for _, arg := range args {
		name, value := arg, ""
		if i := strings.IndexByte(name, '='); i >= 0 {
			name, value = name[:i], name[i+1:]
		}
		if name != "--json" && name != "-json" {
			continue
		}
		if value == "" {
			return true
		}
		if enabled, err := strconv.ParseBool(value); err == nil && enabled {
			return true
		}
	}
	return false
}

func runLifecycleTarget(ctx context.Context, stateRoot, stateDir string, positionals []string, all bool, fn func(dir string) error) error {
	if all {
		if len(positionals) != 0 || stateDir != "" {
			return errors.New(i18n.T("cli.all_conflict"))
		}
		refs, err := connector.DiscoverInstances(stateRoot)
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			return errors.New(i18n.T("cli.no_instances"))
		}
		var errs []error
		for _, ref := range refs {
			if err := fn(ref.Dir); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", ref.DisplayName(), err))
			}
		}
		return errors.Join(errs...)
	}
	if len(positionals) > 1 {
		return errors.New(i18n.T("cli.one_instance_max"))
	}
	target := ""
	if len(positionals) == 1 {
		target = positionals[0]
	}
	dir, err := connector.ResolveTarget(stateRoot, stateDir, target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New(i18n.T("cli.not_paired_connect"))
		}
		return err
	}
	return fn(dir)
}

// parseInterspersedFlags allows flags to appear before or after positional arguments,
// e.g. both `inferlink status --json demo` and `inferlink status demo --json`.
func parseInterspersedFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var positionals []string
	cur := args
	for len(cur) > 0 {
		if err := fs.Parse(cur); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		// Standard flag.FlagSet stops at "--" and leaves remaining args in fs.Args().
		if len(cur) >= len(rest)+1 && cur[len(cur)-len(rest)-1] == "--" {
			positionals = append(positionals, rest...)
			break
		}
		positionals = append(positionals, rest[0])
		cur = rest[1:]
	}
	return positionals, nil
}

type byteSize struct{ value *int64 }

func (s byteSize) String() string {
	if s.value == nil {
		return "0"
	}
	n := *s.value
	if n > 0 && n%(1<<20) == 0 {
		return strconv.FormatInt(n>>20, 10) + "MiB"
	}
	return strconv.FormatInt(n, 10)
}

func (s byteSize) Set(raw string) error {
	multiplier := int64(1)
	for _, unit := range []struct {
		suffix string
		scale  int64
	}{{"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"B", 1}} {
		if strings.HasSuffix(raw, unit.suffix) {
			raw = strings.TrimSuffix(raw, unit.suffix)
			multiplier = unit.scale
			break
		}
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 || n > math.MaxInt64/multiplier {
		return errors.New(i18n.T("cli.bad_byte_size"))
	}
	*s.value = n * multiplier
	return nil
}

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
	"github.com/MarioJames/inferlink/internal/proto"
)

var (
	version   = "dev"
	commit    = "unknown"
	buildDate = "unknown"
)

const usage = `inferlink 私有推理连接器

用法：
  inferlink connect --server <url> --token <code> --upstream <url> [-d] [--name <别名>] [选项]
  inferlink run [实例] [选项]
  inferlink start [实例 | --all] [选项]
  inferlink stop [实例 | --all]
  inferlink restart [实例 | --all] [选项]
  inferlink list [--json]
  inferlink status [实例] [--json] [--check]
  inferlink logs [实例] [-n <行数>] [-f]
  inferlink install [实例]
  inferlink uninstall [实例] [--purge] [--local-only]
  inferlink remove [实例] [--local-only]
  inferlink doctor [实例] [--json]
  inferlink version

别名：ls -> list，rm -> remove
输入 inferlink <子命令> --help 查看详细选项。
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(command(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func command(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprint(out, usage)
		return 0
	}
	if args[0] == "--version" || args[0] == "-v" || args[0] == "version" {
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
		fmt.Fprintf(errOut, "未知子命令 %q\n%s", args[0], usage)
		return 1
	}

	log := slog.New(slog.NewTextHandler(errOut, nil))
	defaultRoot, err := connector.DefaultStateRoot()
	if err != nil {
		log.Error("无法确定默认状态目录", "error", err)
		return 1
	}

	options := connector.Defaults()
	flags := flag.NewFlagSet(subcommand, flag.ContinueOnError)
	flags.SetOutput(errOut)
	flags.Usage = func() {
		fmt.Fprintf(flags.Output(), "用法：inferlink %s [实例] [选项]\n", subcommand)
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

	flags.StringVar(&stateRoot, "state-root", defaultRoot, "多实例状态根目录")
	if subcommand != "list" {
		flags.StringVar(&stateDir, "state-dir", "", "指定单个连接器状态目录（覆盖多实例默认路径）")
	}

	if subcommand == "connect" {
		flags.StringVar(&options.Server, "server", "", "中继服务器 URL（必填）")
		flags.StringVar(&options.Token, "token", "", "配对码（也可通过 --token-stdin 或 INFERLINK_TOKEN 提供）")
		flags.BoolVar(&tokenStdin, "token-stdin", false, "从标准输入读取配对码")
		flags.StringVar(&options.Upstream, "upstream", "", "上游 URL（必填）")
		flags.StringVar(&options.Name, "name", "", "本地实例别名（用于 list/status/stop 等命令）")
		flags.BoolVar(&daemon, "daemon", false, "配对完成后转入后台守护运行")
		flags.BoolVar(&daemon, "d", false, "等同于 --daemon")
		flags.BoolVar(&options.PairOnly, "pair-only", false, "仅配对并写入状态，不常驻运行")
		flags.StringVar(&logFile, "log-file", "", "后台守护模式的日志文件路径")
	}
	if subcommand == "run" {
		flags.StringVar(&options.Server, "server", "", "覆盖已保存的中继服务器 URL")
		flags.StringVar(&options.Upstream, "upstream", "", "覆盖已保存的上游 URL")
		flags.StringVar(&options.Name, "name", "", "设置或更新本地实例别名")
	}
	if subcommand == "connect" || subcommand == "run" {
		flags.IntVar(&options.Sessions, "sessions", options.Sessions, "保持的中继会话数")
		flags.IntVar(&options.MaxConcurrency, "max-concurrency", options.MaxConcurrency, "上游并发请求上限")
		flags.DurationVar(&options.QueueTimeout, "queue-timeout", options.QueueTimeout, "并发队列等待时间")
		flags.DurationVar(&options.ResumeWindow, "resume-window", options.ResumeWindow, "断线后的续传窗口")
		flags.Var(byteSize{&options.ResumeBuffer}, "resume-buffer", "单个请求的续传缓冲上限")
		flags.Var(byteSize{&options.ResumeBufferTotal}, "resume-buffer-total", "所有请求的续传缓冲上限")
		flags.StringVar(&options.CAFile, "ca-file", "", "中继 TLS 的额外根证书文件")
		flags.StringVar(&options.UpstreamCAFile, "upstream-ca-file", "", "HTTPS 上游的根证书文件")
		flags.BoolVar(&options.AllowManagementPaths, "allow-admin-paths", false, "允许访问上游管理路径")
	}
	if subcommand == "start" || subcommand == "restart" {
		flags.StringVar(&logFile, "log-file", "", "后台守护模式的日志文件路径")
	}
	if subcommand == "start" || subcommand == "stop" || subcommand == "restart" {
		flags.BoolVar(&allTargets, "all", false, "对本机全部已配对实例执行操作")
	}
	if subcommand == "list" || subcommand == "status" || subcommand == "doctor" {
		flags.BoolVar(&jsonOut, "json", false, "以 JSON 格式输出结果")
	}
	if subcommand == "status" {
		flags.BoolVar(&checkProbe, "check", false, "主动探测中继与上游可达性")
	}
	if subcommand == "uninstall" {
		flags.BoolVar(&purge, "purge", false, "卸载服务后同时删除本地状态目录")
	}
	if subcommand == "remove" || subcommand == "uninstall" {
		flags.BoolVar(&localOnly, "local-only", false, "仅清理本地状态，不向中继发送解绑请求")
	}
	if subcommand == "logs" {
		flags.IntVar(&logLines, "lines", 50, "显示末尾日志行数")
		flags.IntVar(&logLines, "n", 50, "等同于 --lines")
		flags.BoolVar(&logFollow, "follow", false, "持续跟踪新日志输出")
		flags.BoolVar(&logFollow, "f", false, "等同于 --follow")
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
		return 1
	}

	explicit := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) {
		explicit[f.Name] = true
	})
	options.ExplicitFlags = explicit

	if stateRoot == "" {
		log.Error("命令参数无效：--state-root 不能为空")
		return 1
	}

	switch subcommand {
	case "list":
		if len(positionals) != 0 {
			log.Error("list 不接受位置参数")
			return 1
		}
		err = connector.List(ctx, stateRoot, jsonOut, out)

	case "connect":
		if len(positionals) != 0 {
			log.Error("connect 不接受位置参数")
			return 1
		}
		if daemon && options.PairOnly {
			log.Error("--daemon 与 --pair-only 不能同时使用")
			return 1
		}
		if err = resolveConnectToken(&options, tokenStdin, in); err != nil {
			log.Error("获取配对码失败", "error", err)
			return 1
		}
		if options.Server == "" || options.Token == "" || options.Upstream == "" {
			log.Error("connect 需要 --server、--token（或 --token-stdin / INFERLINK_TOKEN）和 --upstream")
			return 1
		}
		token, parseErr := proto.ParseToken(options.Token)
		if parseErr != nil {
			log.Error("配对码无效", "error", parseErr)
			return 1
		}
		dir, resolveErr := connector.ResolveConnectDir(stateRoot, stateDir, token.ConnectID, options.Name)
		if resolveErr != nil {
			log.Error("无法确定实例目录", "error", resolveErr)
			return 1
		}
		options.StateDir = dir
		if daemon {
			pairOpts := options
			pairOpts.PairOnly = true
			if err = connector.Run(ctx, pairOpts, true, out, log); err == nil {
				err = connector.StartDaemon(ctx, options.StateDir, logFile, out)
			}
		} else {
			err = connector.Run(ctx, options, true, out, log)
		}

	case "run":
		target, ok := singleTarget(positionals, log)
		if !ok {
			return 1
		}
		dir, resolveErr := connector.ResolveTarget(stateRoot, stateDir, target)
		if resolveErr != nil {
			if errors.Is(resolveErr, os.ErrNotExist) {
				log.Error("尚未配对任何实例，请先运行 inferlink connect")
				return 1
			}
			log.Error("无法定位实例", "error", resolveErr)
			return 1
		}
		options.StateDir = dir
		err = runInstance(ctx, options, out, errOut)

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

	case "status":
		target, ok := singleTarget(positionals, log)
		if !ok {
			return 1
		}
		dir, resolveErr := connector.ResolveTarget(stateRoot, stateDir, target)
		if resolveErr != nil {
			if errors.Is(resolveErr, os.ErrNotExist) && target == "" {
				if jsonOut {
					fmt.Fprintln(out, `{"paired":false}`)
				} else {
					fmt.Fprintln(out, "未配对")
				}
				return 0
			}
			log.Error("无法定位实例", "error", resolveErr)
			return 1
		}
		err = connector.StatusWithOptions(ctx, dir, jsonOut, checkProbe, out)

	case "logs":
		target, ok := singleTarget(positionals, log)
		if !ok {
			return 1
		}
		dir, resolveErr := connector.ResolveTarget(stateRoot, stateDir, target)
		if resolveErr != nil {
			if errors.Is(resolveErr, os.ErrNotExist) {
				log.Error("尚未配对任何实例")
				return 1
			}
			log.Error("无法定位实例", "error", resolveErr)
			return 1
		}
		err = connector.Logs(ctx, dir, logLines, logFollow, out, errOut)

	case "install":
		target, ok := singleTarget(positionals, log)
		if !ok {
			return 1
		}
		dir, resolveErr := connector.ResolveTarget(stateRoot, stateDir, target)
		if resolveErr != nil {
			if errors.Is(resolveErr, os.ErrNotExist) {
				log.Error("尚未配对任何实例，请先运行 inferlink connect")
				return 1
			}
			log.Error("无法定位实例", "error", resolveErr)
			return 1
		}
		err = connector.Install(ctx, dir, out, errOut)

	case "uninstall":
		target, ok := singleTarget(positionals, log)
		if !ok {
			return 1
		}
		dir, resolveErr := connector.ResolveTarget(stateRoot, stateDir, target)
		if resolveErr != nil {
			if errors.Is(resolveErr, os.ErrNotExist) {
				log.Error("尚未配对任何实例")
				return 1
			}
			log.Error("无法定位实例", "error", resolveErr)
			return 1
		}
		err = connector.Uninstall(ctx, dir, purge, localOnly, out, errOut)

	case "remove":
		target, ok := singleTarget(positionals, log)
		if !ok {
			return 1
		}
		dir, resolveErr := connector.ResolveTarget(stateRoot, stateDir, target)
		if resolveErr != nil {
			if errors.Is(resolveErr, os.ErrNotExist) {
				log.Error("尚未配对任何实例")
				return 1
			}
			log.Error("无法定位实例", "error", resolveErr)
			return 1
		}
		err = connector.Remove(ctx, dir, localOnly, out, errOut)

	case "doctor":
		target, ok := singleTarget(positionals, log)
		if !ok {
			return 1
		}
		dir, resolveErr := connector.ResolveTarget(stateRoot, stateDir, target)
		if resolveErr != nil {
			if errors.Is(resolveErr, os.ErrNotExist) {
				log.Error("尚未配对任何实例")
				return 1
			}
			log.Error("无法定位实例", "error", resolveErr)
			return 1
		}
		err = connector.Doctor(ctx, dir, jsonOut, out)
	}

	if err != nil {
		log.Error("连接器命令失败", "error", err)
	}
	return connector.ExitCode(err)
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

func resolveConnectToken(options *connector.Options, fromStdin bool, in io.Reader) error {
	if options.Token != "" && fromStdin {
		return errors.New("--token 与 --token-stdin 不能同时使用")
	}
	if fromStdin {
		data, err := io.ReadAll(io.LimitReader(in, 4096))
		if err != nil {
			return err
		}
		options.Token = strings.TrimSpace(string(data))
		clear(data)
		if options.Token == "" {
			return errors.New("标准输入未提供配对码")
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

func singleTarget(positionals []string, log *slog.Logger) (string, bool) {
	if len(positionals) > 1 {
		log.Error("最多只接受一个实例参数")
		return "", false
	}
	if len(positionals) == 1 {
		return positionals[0], true
	}
	return "", true
}

func runLifecycleTarget(ctx context.Context, stateRoot, stateDir string, positionals []string, all bool, fn func(dir string) error) error {
	if all {
		if len(positionals) != 0 || stateDir != "" {
			return errors.New("--all 不能与实例名称或 --state-dir 同时使用")
		}
		refs, err := connector.DiscoverInstances(stateRoot)
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			return errors.New("本机暂无已配对实例")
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
		return errors.New("最多只接受一个实例参数")
	}
	target := ""
	if len(positionals) == 1 {
		target = positionals[0]
	}
	dir, err := connector.ResolveTarget(stateRoot, stateDir, target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("尚未配对任何实例，请先运行 inferlink connect")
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
		return errors.New("请输入非负字节数，可带 KiB、MiB 或 GiB 后缀")
	}
	*s.value = n * multiplier
	return nil
}

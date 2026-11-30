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
	"strconv"
	"strings"
	"syscall"

	"github.com/MarioJames/inferlink/internal/connector"
)

const usage = `inferlink 私有推理连接器

用法：
  inferlink connect --server <url> --token <code> --upstream <url> [选项]
  inferlink run [选项]
  inferlink install [--state-dir <dir>]
  inferlink status [--state-dir <dir>]

输入 inferlink <子命令> --help 查看选项。
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(command(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func command(ctx context.Context, args []string, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprint(out, usage)
		return 0
	}
	subcommand := args[0]
	switch subcommand {
	case "connect", "run", "install", "status":
	default:
		fmt.Fprintf(errOut, "未知子命令 %q\n%s", subcommand, usage)
		return 1
	}

	log := slog.New(slog.NewTextHandler(errOut, nil))
	dir, err := connector.DefaultStateDir()
	if err != nil {
		log.Error("无法确定默认状态目录", "error", err)
		return 1
	}
	options := connector.Defaults()
	flags := flag.NewFlagSet(subcommand, flag.ContinueOnError)
	flags.SetOutput(errOut)
	flags.Usage = func() {
		fmt.Fprintf(flags.Output(), "用法：inferlink %s [选项]\n", subcommand)
		flags.PrintDefaults()
	}
	flags.StringVar(&options.StateDir, "state-dir", dir, "连接器状态目录")
	if subcommand == "connect" {
		flags.StringVar(&options.Server, "server", "", "中继服务器 URL（必填）")
		flags.StringVar(&options.Token, "token", "", "Admin 配对码（必填）")
		flags.StringVar(&options.Upstream, "upstream", "", "上游 URL（必填）")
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
		flags.BoolVar(&options.AllowAdminPaths, "allow-admin-paths", false, "允许访问上游管理路径")
	}

	// The flag package writes help to its error stream by default.
	for _, arg := range args[1:] {
		if arg == "--help" || arg == "-h" {
			flags.SetOutput(out)
			break
		}
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	if flags.NArg() != 0 || options.StateDir == "" {
		log.Error("命令参数无效")
		return 1
	}
	switch subcommand {
	case "connect":
		if options.Server == "" || options.Token == "" || options.Upstream == "" {
			log.Error("connect 需要 --server、--token 和 --upstream")
			return 1
		}
		err = connector.Run(ctx, options, true, out, log)
	case "run":
		err = connector.Run(ctx, options, false, out, log)
	case "install":
		err = connector.Install(ctx, options.StateDir, out, errOut)
	case "status":
		err = connector.Status(options.StateDir, out)
	}
	if err != nil {
		log.Error("连接器命令失败", "error", err)
	}
	return connector.ExitCode(err)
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

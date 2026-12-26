package i18n

// catalog maps each key to its Simplified Chinese, Hong Kong Traditional
// Chinese and English text. Keep placeholders identical across languages;
// TestCatalogPlaceholdersMatch enforces it.
var catalog = map[string]msg{
	// Help and flags.
	"cli.usage": {
		`inferlink 私有推理连接器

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
`,
		`inferlink 私有推理連接器

用法：
  inferlink connect --server <url> --token <code> --upstream <url> [-d] [--name <別名>] [選項]
  inferlink run [實例] [選項]
  inferlink start [實例 | --all] [選項]
  inferlink stop [實例 | --all]
  inferlink restart [實例 | --all] [選項]
  inferlink list [--json]
  inferlink status [實例] [--json] [--check]
  inferlink logs [實例] [-n <行數>] [-f]
  inferlink install [實例]
  inferlink uninstall [實例] [--purge] [--local-only]
  inferlink remove [實例] [--local-only]
  inferlink doctor [實例] [--json]
  inferlink version

別名：ls -> list，rm -> remove
輸入 inferlink <子命令> --help 查看詳細選項。
`,
		`inferlink private inference connector

Usage:
  inferlink connect --server <url> --token <code> --upstream <url> [-d] [--name <alias>] [options]
  inferlink run [instance] [options]
  inferlink start [instance | --all] [options]
  inferlink stop [instance | --all]
  inferlink restart [instance | --all] [options]
  inferlink list [--json]
  inferlink status [instance] [--json] [--check]
  inferlink logs [instance] [-n <lines>] [-f]
  inferlink install [instance]
  inferlink uninstall [instance] [--purge] [--local-only]
  inferlink remove [instance] [--local-only]
  inferlink doctor [instance] [--json]
  inferlink version

Aliases: ls -> list, rm -> remove
Run inferlink <subcommand> --help for detailed options.
`},
	"cli.subcommand_usage": {"用法：inferlink %s [实例] [选项]\n", "用法：inferlink %s [實例] [選項]\n", "Usage: inferlink %s [instance] [options]\n"},
	"flag.same_as":         {"等同于 %s", "等同 %s", "Same as %s"},
	"flag.state_root":      {"多实例状态根目录", "多實例狀態根目錄", "Root directory for multi-instance state"},
	"flag.state_dir":       {"指定单个连接器状态目录（覆盖多实例默认路径）", "指定單一連接器狀態目錄（覆蓋多實例預設路徑）", "State directory of a single connector (overrides the multi-instance default path)"},
	"flag.server":          {"中继服务器 URL（必填）", "中繼伺服器 URL（必填）", "Relay server URL (required)"},
	"flag.token":           {"配对码（也可通过 --token-stdin 或 INFERLINK_TOKEN 提供）", "配對碼（亦可透過 --token-stdin 或 INFERLINK_TOKEN 提供）", "Pairing code (can also come from --token-stdin or INFERLINK_TOKEN)"},
	"flag.token_stdin":     {"从标准输入读取配对码", "從標準輸入讀取配對碼", "Read the pairing code from standard input"},
	"flag.upstream":        {"上游 URL（必填）", "上游 URL（必填）", "Upstream URL (required)"},
	"flag.name":            {"本地实例别名（用于 list/status/stop 等命令）", "本機實例別名（用於 list/status/stop 等指令）", "Local instance alias (used by list, status, stop and other commands)"},
	"flag.daemon":          {"配对完成后转入后台守护运行", "配對完成後轉為背景常駐執行", "Keep running in the background after pairing"},
	"flag.pair_only":       {"仅配对并写入状态，不常驻运行", "僅配對並寫入狀態，不常駐執行", "Pair and save state only, without staying running"},
	"flag.log_file":        {"后台守护模式的日志文件路径", "背景常駐模式的日誌檔案路徑", "Log file path for background mode"},
	"flag.run_server":      {"覆盖已保存的中继服务器 URL", "覆蓋已儲存的中繼伺服器 URL", "Override the saved relay server URL"},
	"flag.run_upstream":    {"覆盖已保存的上游 URL", "覆蓋已儲存的上游 URL", "Override the saved upstream URL"},
	"flag.run_name":        {"设置或更新本地实例别名", "設定或更新本機實例別名", "Set or update the local instance alias"},
	"flag.sessions":        {"保持的中继会话数", "保持的中繼會話數", "Number of relay sessions to keep open"},
	"flag.max_concurrency": {"上游并发请求上限", "上游並行請求上限", "Maximum concurrent upstream requests"},
	"flag.queue_timeout":   {"并发队列等待时间", "並行隊列等候時間", "How long a request may wait in the concurrency queue"},
	"flag.resume_window":   {"断线后的续传窗口", "斷線後的續傳窗口", "Resume window after a disconnect"},
	"flag.resume_buffer":   {"单个请求的续传缓冲上限", "單一請求的續傳緩衝上限", "Resume buffer limit per request"},
	"flag.resume_total":    {"所有请求的续传缓冲上限", "所有請求的續傳緩衝上限", "Resume buffer limit across all requests"},
	"flag.ca_file":         {"中继 TLS 的额外根证书文件", "中繼 TLS 的額外根證書檔案", "Extra root certificate file for relay TLS"},
	"flag.upstream_ca":     {"HTTPS 上游的根证书文件", "HTTPS 上游的根證書檔案", "Root certificate file for an HTTPS upstream"},
	"flag.allow_admin":     {"允许访问上游管理路径", "允許存取上游管理路徑", "Allow access to upstream admin paths"},
	"flag.all":             {"对本机全部已配对实例执行操作", "對本機所有已配對實例執行操作", "Apply to every paired instance on this host"},
	"flag.json":            {"以 JSON 格式输出结果", "以 JSON 格式輸出結果", "Write the result as JSON"},
	"flag.check":           {"主动探测中继与上游可达性", "主動探測中繼與上游能否連線", "Actively check whether the relay and upstream are reachable"},
	"flag.purge":           {"卸载服务后同时删除本地状态目录", "解除安裝服務後一併刪除本機狀態目錄", "Also delete the local state directory after removing the service"},
	"flag.local_only":      {"仅清理本地状态，不向中继发送解绑请求", "僅清理本機狀態，不向中繼發送解除綁定請求", "Clean up local state only, without asking the relay to unpair"},
	"flag.lines":           {"显示末尾日志行数", "顯示日誌末尾行數", "Number of most recent log lines to show"},
	"flag.follow":          {"持续跟踪新日志输出", "持續追蹤新的日誌輸出", "Keep showing new log output"},
	"cli.bad_byte_size":    {"请输入非负字节数，可带 KiB、MiB 或 GiB 后缀", "請輸入非負位元組數，可加 KiB、MiB 或 GiB 後綴", "Enter a non-negative number of bytes, optionally ending in KiB, MiB or GiB"},

	// Command-level errors.
	"cli.unknown_subcommand":    {"未知子命令 %q", "未知子命令 %q", "Unknown subcommand %q"},
	"cli.no_default_root":       {"无法确定默认状态目录", "無法確定預設狀態目錄", "Could not determine the default state directory"},
	"cli.no_default_root_err":   {"无法确定默认状态目录：%s", "無法確定預設狀態目錄：%s", "Could not determine the default state directory: %s"},
	"cli.empty_state_root":      {"--state-root 不能为空", "--state-root 不能為空", "--state-root cannot be empty"},
	"cli.invalid_state_root":    {"命令参数无效：--state-root 不能为空", "指令參數無效：--state-root 不能為空", "Invalid arguments: --state-root cannot be empty"},
	"cli.no_positionals":        {"%s 不接受位置参数", "%s 不接受位置參數", "%s does not take positional arguments"},
	"cli.daemon_pair_only":      {"--daemon 与 --pair-only 不能同时使用", "--daemon 與 --pair-only 不能同時使用", "--daemon and --pair-only cannot be used together"},
	"cli.json_needs_mode":       {"--json 需要与 --daemon 或 --pair-only 一起使用", "--json 需要與 --daemon 或 --pair-only 一起使用", "--json requires --daemon or --pair-only"},
	"cli.token_read_failed":     {"获取配对码失败", "取得配對碼失敗", "Could not get the pairing code"},
	"cli.token_read_failed_err": {"获取配对码失败：%s", "取得配對碼失敗：%s", "Could not get the pairing code: %s"},
	"cli.connect_required":      {"connect 需要 --server、--token（或 --token-stdin / INFERLINK_TOKEN）和 --upstream", "connect 需要 --server、--token（或 --token-stdin / INFERLINK_TOKEN）和 --upstream", "connect requires --server, --token (or --token-stdin / INFERLINK_TOKEN) and --upstream"},
	"cli.token_invalid":         {"配对码无效", "配對碼無效", "Invalid pairing code"},
	"cli.token_invalid_err":     {"配对码无效：%s", "配對碼無效：%s", "Invalid pairing code: %s"},
	"cli.no_instance_dir":       {"无法确定实例目录", "無法確定實例目錄", "Could not determine the instance directory"},
	"cli.no_instance_dir_err":   {"无法确定实例目录：%s", "無法確定實例目錄：%s", "Could not determine the instance directory: %s"},
	"cli.connected_no_status":   {"连接成功但无法读取实例状态：%w", "連線成功，但無法讀取實例狀態：%w", "Connected, but could not read the instance status: %w"},
	"cli.not_paired_connect":    {"尚未配对任何实例，请先运行 inferlink connect", "尚未配對任何實例，請先執行 inferlink connect", "No instance is paired yet. Run inferlink connect first"},
	"cli.not_paired":            {"尚未配对任何实例", "尚未配對任何實例", "No instance is paired yet"},
	"cli.locate_failed":         {"无法定位实例", "無法找到實例", "Could not locate the instance"},
	"cli.command_failed":        {"连接器命令失败", "連接器指令失敗", "Connector command failed"},
	"cli.all_conflict":          {"--all 不能与实例名称或 --state-dir 同时使用", "--all 不能與實例名稱或 --state-dir 同時使用", "--all cannot be combined with an instance name or --state-dir"},
	"cli.no_instances":          {"本机暂无已配对实例", "本機暫無已配對實例", "No paired instances on this host"},
	"cli.one_instance_max":      {"最多只接受一个实例参数", "最多只接受一個實例參數", "Specify at most one instance"},
	"cli.token_conflict":        {"--token 与 --token-stdin 不能同时使用", "--token 與 --token-stdin 不能同時使用", "--token and --token-stdin cannot be used together"},
	"cli.token_stdin_empty":     {"标准输入未提供配对码", "標準輸入未提供配對碼", "No pairing code was provided on standard input"},

	// Autostart offer after an interactive connect -d.
	"autostart.ask_system":   {"是否将推理连接设为开机自启？[y/N] ", "是否將推理連線設為開機時自動啟動？[y/N] ", "Start the inference connection automatically at boot? [y/N] "},
	"autostart.ask_user":     {"是否配置推理连接自动启动？用户级服务默认在登录后启动。[y/N] ", "是否設定推理連線自動啟動？使用者層級服務預設在登入後啟動。[y/N] ", "Start the inference connection automatically? User services start after you sign in by default. [y/N] "},
	"autostart.failed":       {"自动启动配置失败：%v\n", "自動啟動設定失敗：%v\n", "Could not set up automatic startup: %v\n"},
	"autostart.restore_fail": {"无法恢复后台连接：%w", "無法恢復背景連線：%w", "Could not restore the background connection: %w"},
	"autostart.still_bg":     {"连接继续在后台运行。", "連線繼續在背景執行。", "The connection keeps running in the background."},

	// Pairing and connection.
	"conn.name_invalid":        {"--name %q 无效：仅允许字母、数字、点、下划线和连字符，且以字母或数字开头（最多 64 字符）", "--name %q 無效：只可使用字母、數字、點、底線和連字號，並以字母或數字開頭（最多 64 個字元）", "--name %q is invalid: use letters, digits, dots, underscores and hyphens, starting with a letter or digit (up to 64 characters)"},
	"conn.token_invalid":       {"--token 无效：%w", "--token 無效：%w", "--token is invalid: %w"},
	"conn.renew_on_start":      {"启动时续期失败：%w", "啟動時續期失敗：%w", "Certificate renewal at startup failed: %w"},
	"conn.limits_invalid":      {"会话数和并发数必须大于零，超时和缓冲区大小必须为非负值", "會話數和並行數必須大於零，逾時和緩衝區大小必須為非負值", "Sessions and concurrency must be greater than zero; timeouts and buffer sizes must not be negative"},
	"conn.read_state_dir":      {"读取 --state-dir %q 失败：%w", "讀取 --state-dir %q 失敗：%w", "Could not read --state-dir %q: %w"},
	"conn.state_dir_taken":     {"--state-dir %q 已配对到 %s，请为 %s 使用另一个 --state-dir", "--state-dir %q 已配對到 %s，請為 %s 使用另一個 --state-dir", "--state-dir %q is already paired to %s; use another --state-dir for %s"},
	"conn.paired":              {"配对成功  %sconnectId=%s  指纹 %s\n", "配對成功  %sconnectId=%s  指紋 %s\n", "Paired  %sconnectId=%s  fingerprint %s\n"},
	"conn.upstream_ok":         {"上游可达  %s\n", "上游可連線  %s\n", "Upstream reachable  %s\n"},
	"conn.upstream_down":       {"上游不可达  %s\n", "上游無法連線  %s\n", "Upstream unreachable  %s\n"},
	"conn.connected_sessions":  {"已连接  %d 条会话\n", "已連線  %d 個會話\n", "Connected  %d sessions\n"},
	"conn.revoked":             {"连接器已被撤销 (%s)", "連接器已被撤銷 (%s)", "The connector has been revoked (%s)"},
	"conn.cert_still_rejected": {"续期后证书仍被拒绝 (%s)", "續期後證書仍被拒絕 (%s)", "The certificate was still rejected after renewal (%s)"},
	"conn.cert_renew_failed":   {"证书被拒绝且续期失败：%v", "證書被拒絕，且續期失敗：%v", "The certificate was rejected and renewal failed: %v"},
	"conn.session_failed":      {"中继会话连接失败", "中繼會話連線失敗", "Relay session connection failed"},
	"conn.ws_failed":           {"无法建立中继 WebSocket 会话", "無法建立中繼 WebSocket 會話", "Could not open a relay WebSocket session"},
	"conn.ws_no_subprotocol":   {"中继未协商隧道 WebSocket 子协议", "中繼未協商隧道 WebSocket 子協定", "The relay did not negotiate the tunnel WebSocket subprotocol"},
	"conn.http_event":          {"隧道 HTTP 服务事件", "隧道 HTTP 服務事件", "Tunnel HTTP server event"},
	"conn.control_failed":      {"本地控制接口启动失败", "本機控制介面啟動失敗", "The local control interface failed to start"},
	"conn.renew_failed":        {"证书续期失败", "證書續期失敗", "Certificate renewal failed"},
	"conn.stop_not_accepted":   {"控制端未接受停止请求", "控制端未接受停止請求", "The control endpoint did not accept the stop request"},

	// Relay pairing responses.
	"pair.relay_http":        {"中继返回 HTTP %d (%s)", "中繼傳回 HTTP %d (%s)", "The relay returned HTTP %d (%s)"},
	"pair.no_ca_in_file":     {"%s 中没有有效的 CA 证书", "%s 中沒有有效的 CA 證書", "%s contains no valid CA certificate"},
	"pair.relay_unreachable": {"无法连接中继：%w", "無法連線到中繼：%w", "Could not connect to the relay: %w"},
	"pair.bad_cert_response": {"中继返回无效的证书响应", "中繼傳回無效的證書回應", "The relay returned an invalid certificate response"},
	"pair.bad_ca":            {"中继返回无效的 CA 证书", "中繼傳回無效的 CA 證書", "The relay returned an invalid CA certificate"},
	"pair.bad_client_cert":   {"中继返回无效的客户端证书：%w", "中繼傳回無效的用戶端證書：%w", "The relay returned an invalid client certificate: %w"},
	"pair.bad_conn_cert":     {"中继返回无效的连接器证书：%w", "中繼傳回無效的連接器證書：%w", "The relay returned an invalid connector certificate: %w"},
	"pair.rejected":          {"配对被拒绝 (%s)，请让管理端生成新的连接命令", "配對被拒絕 (%s)，請讓管理端產生新的連線指令", "Pairing was rejected (%s). Ask the administrator for a new connect command"},

	// Local state.
	"state.dir_locked":       {"--state-dir %q 已被另一个连接器进程占用", "--state-dir %q 已被另一個連接器程序佔用", "--state-dir %q is in use by another connector process"},
	"state.bad_version":      {"不支持的 state.json 版本", "不支援的 state.json 版本", "Unsupported state.json version"},
	"state.key_not_pkcs8":    {"key.pem 需要 PKCS#8 私钥", "key.pem 需要 PKCS#8 私鑰", "key.pem must hold a PKCS#8 private key"},
	"state.key_not_p256":     {"key.pem 需要 ECDSA P-256 私钥", "key.pem 需要 ECDSA P-256 私鑰", "key.pem must hold an ECDSA P-256 private key"},
	"state.cert_id_mismatch": {"证书身份与 state.json 不一致", "證書身分與 state.json 不一致", "The certificate identity does not match state.json"},
	"state.cert_fp_mismatch": {"证书指纹与 state.json 不一致", "證書指紋與 state.json 不一致", "The certificate fingerprint does not match state.json"},
	"state.bad_ticket_pem":   {"无效的票据公钥 PEM", "無效的票據公鑰 PEM", "Invalid ticket public key PEM"},
	"state.ticket_not_ed":    {"票据公钥需要 Ed25519", "票據公鑰必須為 Ed25519", "The ticket public key must be Ed25519"},
	"state.bad_queue":        {"state.json 中 queueTimeout 无效：%w", "state.json 中的 queueTimeout 無效：%w", "Invalid queueTimeout in state.json: %w"},
	"state.bad_resume":       {"state.json 中 resumeWindow 无效：%w", "state.json 中的 resumeWindow 無效：%w", "Invalid resumeWindow in state.json: %w"},
	"state.bad_url":          {"%s 需要有效的 HTTP 或 HTTPS URL", "%s 需要有效的 HTTP 或 HTTPS URL", "%s needs a valid HTTP or HTTPS URL"},

	// Instance layout.
	"layout.read_state":     {"读取 %q 中的 state.json 失败：%w", "讀取 %q 中的 state.json 失敗：%w", "Could not read state.json in %q: %w"},
	"layout.dir_and_name":   {"不能同时指定 --state-dir 和实例名称", "不能同時指定 --state-dir 和實例名稱", "Specify either --state-dir or an instance name, not both"},
	"layout.many_instances": {"本机存在 %d 个实例（%s），请指定实例名称或 connectId", "本機有 %d 個實例（%s），請指定實例名稱或 connectId", "This host has %d instances (%s); specify an instance name or connectId"},
	"layout.not_found":      {"未找到实例 %q（可运行 inferlink list 查看已有实例）", "找不到實例 %q（可執行 inferlink list 查看現有實例）", "Instance %q not found (run inferlink list to see existing instances)"},
	"layout.name_taken":     {"实例名称 %q 已被 %s 使用，请更换 --name", "實例名稱 %q 已被 %s 使用，請更換 --name", "Instance name %q is already used by %s; choose another --name"},

	// Background process lifecycle.
	"daemon.already_running":       {"实例已在运行中", "實例已在執行中", "The instance is already running"},
	"daemon.already_running_label": {"实例 %s 已在运行中", "實例 %s 已在執行中", "Instance %s is already running"},
	"daemon.read_state":            {"读取实例状态失败：%w", "讀取實例狀態失敗：%w", "Could not read the instance state: %w"},
	"daemon.read_key":              {"读取实例私钥失败：%w", "讀取實例私鑰失敗：%w", "Could not read the instance private key: %w"},
	"daemon.spawn_failed":          {"启动后台进程失败：%w", "啟動背景程序失敗：%w", "Could not start the background process: %w"},
	"daemon.started":               {"已在后台启动  %sconnectId=%s  pid=%d  会话 %d/%d  日志 %s\n", "已在背景啟動  %sconnectId=%s  pid=%d  會話 %d/%d  日誌 %s\n", "Started in the background  %sconnectId=%s  pid=%d  sessions %d/%d  log %s\n"},
	"daemon.exited":                {"后台进程意外退出，请查看日志：%s", "背景程序意外結束，請查看日誌：%s", "The background process exited unexpectedly; see the log: %s"},
	"daemon.ready_read_failed":     {"读取后台进程就绪状态失败：%w", "讀取背景程序就緒狀態失敗：%w", "Could not read the background process readiness: %w"},
	"daemon.started_waiting":       {"已在后台启动（等待中继连接）  %sconnectId=%s  pid=%d  日志 %s\n", "已在背景啟動（等待中繼連線）  %sconnectId=%s  pid=%d  日誌 %s\n", "Started in the background (waiting for the relay)  %sconnectId=%s  pid=%d  log %s\n"},
	"daemon.not_ready":             {"后台进程在 %s 内未就绪，请查看日志：%s", "背景程序在 %s 內未就緒，請查看日誌：%s", "The background process was not ready within %s; see the log: %s"},
	"daemon.stop_unit_failed":      {"停止 systemd 服务 %s 失败：%w", "停止 systemd 服務 %s 失敗：%w", "Could not stop systemd service %s: %w"},
	"daemon.stopped_service":       {"已停止服务  %s（%s）\n", "已停止服務  %s（%s）\n", "Stopped service  %s (%s)\n"},
	"daemon.not_running":           {"未运行  %s\n", "未執行  %s\n", "Not running  %s\n"},
	"daemon.stopped":               {"已停止  %s\n", "已停止  %s\n", "Stopped  %s\n"},
	"daemon.no_pid":                {"实例运行中，但无法获取进程 PID（%w）", "實例執行中，但無法取得程序 PID（%w）", "The instance is running, but its process PID is unavailable (%w)"},
	"daemon.signal_failed":         {"向进程 %d 发送停止信号失败：%w", "向程序 %d 發送停止訊號失敗：%w", "Could not send the stop signal to process %d: %w"},
	"daemon.exit_timeout":          {"等待连接器进程退出超时", "等候連接器程序結束逾時", "Timed out waiting for the connector process to exit"},
	"daemon.restart_unit_failed":   {"重启 systemd 服务 %s 失败：%w", "重新啟動 systemd 服務 %s 失敗：%w", "Could not restart systemd service %s: %w"},
	"daemon.restarted_service":     {"已重启服务  %s（%s）\n", "已重新啟動服務  %s（%s）\n", "Restarted service  %s (%s)\n"},

	// systemd install, uninstall and remove.
	"install.unpair_failed":  {"通知中继解绑失败", "通知中繼解除綁定失敗", "Could not ask the relay to unpair"},
	"install.not_paired":     {"安装服务前请先完成配对（读取 %q 失败：%w）", "安裝服務前請先完成配對（讀取 %q 失敗：%w）", "Pair before installing the service (could not read %q: %w)"},
	"install.need_key":       {"安装服务前需要有效私钥：%w", "安裝服務前需要有效的私鑰：%w", "Installing the service needs a valid private key: %w"},
	"install.bad_identity":   {"实例身份无效：%w", "實例身分無效：%w", "Invalid instance identity: %w"},
	"install.handoff_failed": {"停止现有进程以便 systemd 接管失败：%w", "停止現有程序以交由 systemd 接管失敗：%w", "Could not stop the running process for systemd to take over: %w"},
	"install.done":           {"已安装并启用  %s\n", "已安裝並啟用  %s\n", "Installed and enabled  %s\n"},
	"install.reload_failed":  {"systemctl daemon-reload 失败：%w", "systemctl daemon-reload 失敗：%w", "systemctl daemon-reload failed: %w"},
	"install.enable_failed":  {"systemctl enable --now 失败：%w", "systemctl enable --now 失敗：%w", "systemctl enable --now failed: %w"},
	"install.removed_unit":   {"已卸载服务  %s\n", "已解除安裝服務  %s\n", "Removed service  %s\n"},
	"install.no_unit":        {"未找到对应的 systemd 服务单元\n", "找不到對應的 systemd 服務單元\n", "No matching systemd service unit found\n"},
	"remove.note_local":      {"（未通知中继解绑）", "（未通知中繼解除綁定）", " (the relay was not asked to unpair)"},
	"remove.unpair_hint":     {"%w：%w（如需仅清理本机状态，请加 --local-only）", "%w：%w（如只需清理本機狀態，請加上 --local-only）", "%w: %w (to clean up only this host, add --local-only)"},
	"remove.note_invalid":    {"（中继侧凭证已失效或已解绑）", "（中繼端憑證已失效或已解除綁定）", " (the relay credentials were already invalid or unpaired)"},
	"remove.note_unpaired":   {"（已向中继解绑）", "（已向中繼解除綁定）", " (unpaired on the relay)"},
	"remove.done":            {"已移除本地实例  %s%s\n", "已移除本機實例  %s%s\n", "Removed local instance  %s%s\n"},

	// Logs.
	"logs.journal_failed": {"读取 journalctl 日志失败：%w", "讀取 journalctl 日誌失敗：%w", "Could not read journalctl logs: %w"},
	"logs.no_file":        {"未找到日志文件 %s（仅后台 daemon 模式写入该文件，systemd 服务请用 journalctl 查看）", "找不到日誌檔案 %s（只有背景 daemon 模式會寫入此檔案，systemd 服務請用 journalctl 查看）", "Log file %s not found (only background daemon mode writes it; for a systemd service use journalctl)"},

	// status and list.
	"status.unpaired":         {"未配对", "未配對", "Not paired"},
	"status.paired_stopped":   {"已配对，未运行", "已配對，未執行", "Paired, not running"},
	"status.running_sessions": {"已配对，进程运行中（会话 %d/%d）", "已配對，程序執行中（會話 %d/%d）", "Paired, process running (sessions %d/%d)"},
	"status.running":          {"已配对，进程运行中", "已配對，程序執行中", "Paired, process running"},
	"status.header":           {"%s  %sconnectId=%s  指纹 %s\n", "%s  %sconnectId=%s  指紋 %s\n", "%s  %sconnectId=%s  fingerprint %s\n"},
	"status.process":          {"  进程:     pid=%d  模式=%s", "  程序:     pid=%d  模式=%s", "  Process:        pid=%d  mode=%s"},
	"status.started_at":       {"  启动于=%s", "  啟動於=%s", "  started=%s"},
	"status.last_error":       {"  最近错误: %s\n", "  最近錯誤: %s\n", "  Last error:     %s\n"},
	"status.relay":            {"  中继:     %s\n", "  中繼:     %s\n", "  Relay:          %s\n"},
	"status.upstream":         {"  上游:     %s\n", "  上游:     %s\n", "  Upstream:       %s\n"},
	"status.domain":           {"  域名:     %s\n", "  網域:     %s\n", "  Domain:         %s\n"},
	"status.cert_expiry":      {"  证书到期: %s（剩余 %d 天）\n", "  證書到期: %s（剩餘 %d 天）\n", "  Cert expires:   %s (%d days left)\n"},
	"status.unit_inactive":    {"未激活", "未啟用", "inactive"},
	"status.unit_active":      {"运行中", "執行中", "active"},
	"status.service":          {"  系统服务: %s（%s）\n", "  系統服務: %s（%s）\n", "  Service:        %s (%s)\n"},
	"status.log":              {"  日志:     %s\n", "  日誌:     %s\n", "  Log:            %s\n"},
	"status.state_dir":        {"  状态目录: %s\n", "  狀態目錄: %s\n", "  State dir:      %s\n"},
	"status.unreachable":      {"不可达", "無法連線", "unreachable"},
	"status.reachable":        {"可达", "可連線", "reachable"},
	"status.relay_probe":      {"  中继探测: %s\n", "  中繼探測: %s\n", "  Relay check:    %s\n"},
	"status.upstream_probe":   {"  上游探测: %s（%s）\n", "  上游探測: %s（%s）\n", "  Upstream check: %s (%s)\n"},
	"list.empty":              {"暂无已配对实例", "暫無已配對實例", "No paired instances"},
	"list.stopped":            {"已停止", "已停止", "stopped"},
	"list.online":             {"在线 (%d/%d)", "在線 (%d/%d)", "online (%d/%d)"},
	"list.reconnecting":       {"重连中 (%s)", "重新連線中 (%s)", "reconnecting (%s)"},
	"list.connecting":         {"连接中 (0/%d)", "連線中 (0/%d)", "connecting (0/%d)"},
	"list.cert_expired":       {"已过期", "已過期", "expired"},

	// doctor.
	"doctor.read_state":    {"读取 state.json 失败：%v", "讀取 state.json 失敗：%v", "Could not read state.json: %v"},
	"doctor.read_key":      {"读取 key.pem 失败：%v", "讀取 key.pem 失敗：%v", "Could not read key.pem: %v"},
	"doctor.identity":      {"身份校验失败：%v", "身分驗證失敗：%v", "Identity check failed: %v"},
	"doctor.cert_invalid":  {"证书校验失败：%v", "證書驗證失敗：%v", "Certificate check failed: %v"},
	"doctor.cert_expired":  {"证书已于 %s 过期", "證書已於 %s 過期", "The certificate expired on %s"},
	"doctor.cert_renew":    {"证书剩余 %d 天，启动时将自动续期", "證書剩餘 %d 天，啟動時會自動續期", "The certificate has %d days left and renews automatically at startup"},
	"doctor.cert_ok":       {"证书有效（剩余 %d 天，到期 %s）", "證書有效（剩餘 %d 天，於 %s 到期）", "The certificate is valid (%d days left, expires %s)"},
	"doctor.identity_ok":   {"身份与指纹一致（%s）", "身分與指紋一致（%s）", "Identity matches the fingerprint (%s)"},
	"doctor.running":       {"运行中（pid=%d，模式=%s，会话 %d/%d）", "執行中（pid=%d，模式=%s，會話 %d/%d）", "Running (pid=%d, mode=%s, sessions %d/%d)"},
	"doctor.no_sessions":   {"进程运行中但尚无就绪会话（pid=%d，最近错误=%s）", "程序執行中，但尚無就緒會話（pid=%d，最近錯誤=%s）", "The process is running but no session is ready yet (pid=%d, last error=%s)"},
	"doctor.not_running":   {"当前未运行", "目前未執行", "Not running"},
	"doctor.relay_down":    {"无法访问中继 %s%s", "無法連線到中繼 %s%s", "Cannot reach the relay at %s%s"},
	"doctor.clock_skew":    {"中继可达，但本地时钟偏差 %s（超过 ±%s 限制）", "中繼可連線，但本機時鐘偏差 %s（超過 ±%s 上限）", "The relay is reachable, but the local clock is off by %s (limit ±%s)"},
	"doctor.relay_ok_skew": {"中继可达（时钟偏差 %s）", "中繼可連線（時鐘偏差 %s）", "The relay is reachable (clock skew %s)"},
	"doctor.relay_ok":      {"中继 %s 可达", "中繼 %s 可連線", "The relay at %s is reachable"},
	"doctor.upstream_ca":   {"上游 CA 配置无效：%v", "上游 CA 設定無效：%v", "Invalid upstream CA setting: %v"},
	"doctor.found_issues":  {"诊断发现异常项", "診斷發現異常項目", "The diagnosis found problems"},

	// Upstream probe details.
	"probe.bad_url":       {"上游 URL 无效（无法发起探测）", "上游 URL 無效（無法發出探測）", "Invalid upstream URL (cannot probe)"},
	"probe.no_request":    {"%s：无法创建探测请求", "%s：無法建立探測請求", "%s: could not create the probe request"},
	"probe.starting":      {"%s 返回 HTTP %d（推理服务可能正在启动或加载模型）", "%s 傳回 HTTP %d（推理服務可能正在啟動或載入模型）", "%s returned HTTP %d (the inference service may be starting or loading a model)"},
	"probe.auth_required": {"%s 服务在线，但探活需要上游 API Key（HTTP %d）", "%s 服務在線，但探測需要上游 API Key（HTTP %d）", "%s is online, but the probe needs the upstream API key (HTTP %d)"},
	"probe.refused":       {"%s 端口无监听（推理服务未启动或已退出）", "%s 連接埠沒有監聽（推理服務未啟動或已結束）", "Nothing is listening on %s (the inference service is not started or has exited)"},
	"probe.timeout":       {"%s 请求超时（推理服务可能正在加载模型或过载）", "%s 請求逾時（推理服務可能正在載入模型或負載過高）", "%s timed out (the inference service may be loading a model or overloaded)"},
	"probe.models":        {"（%d 个模型）", "（%d 個模型）", " (models: %d)"},
}

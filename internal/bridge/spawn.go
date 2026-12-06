// spawn.go — bridge spawn command
package bridge

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kishibashi3/agent-hub-control/internal/bridgecfg"
	"github.com/kishibashi3/agent-hub-control/internal/config"
	"github.com/kishibashi3/agent-hub-control/internal/state"
	"github.com/spf13/cobra"
)

const (
	defaultSpawnTimeoutS = 30
	defaultBridgeType    = "bridge-claude2"
)

func NewSpawnCmd() *cobra.Command {
	var (
		workdir     string
		tenant      string
		bridgeType  string
		timeout     int
		displayName string
		model       string
		bin         string
	)

	cmd := &cobra.Command{
		Use:   "spawn [<handle>]",
		Short: "Spawn a bridge worker (saves a bridge config if none exists, so fleet can revive it)",
		// Accept 0 args (--participant flag) or 1 positional arg (handle).
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if u, _ := cmd.Flags().GetString("user"); u != "" {
				return fmt.Errorf("--user は廃止されました。--participant / -p を使用してください。")
			}

			// Resolve handle: positional arg > --participant flag.
			participant, _ := cmd.Flags().GetString("participant")
			if len(args) > 0 {
				participant = args[0]
			}
			if participant == "" {
				return fmt.Errorf("handle is required (positional arg or --participant)")
			}

			// Apply saved config as defaults for unset flags.
			cfg, err := bridgecfg.Load(participant)
			if err != nil {
				return fmt.Errorf("load bridge config: %w", err)
			}
			if cfg != nil {
				if workdir == "" {
					workdir = cfg.Workdir
				}
				if !cmd.Flags().Changed("tenant") && tenant == "" {
					tenant = cfg.Tenant
				}
				if !cmd.Flags().Changed("type") && bridgeType == defaultBridgeType && cfg.BridgeType != "" {
					bridgeType = cfg.BridgeType
				}
				if displayName == "" {
					displayName = cfg.DisplayName
				}
			}
			// model: 明示された --model (空文字でも「渡さない」の明示) > 保存 config > 空。
			// 出所を state に残し、status で "(source: flag|config)" と表示できるようにする (PR #67 review)。
			ms := modelSpec{}
			switch {
			case cmd.Flags().Changed("model"):
				ms = modelSpec{ID: model, Source: modelSourceFlag}
			case cfg != nil && cfg.Model != "":
				ms = modelSpec{ID: cfg.Model, Source: modelSourceConfig}
			}

			// bin: 明示された --bin (空文字なら固定しない = env / 既定の symlink) > 保存 config > 固定なし (issue #88)。
			bs, err := spawnBinSpec(cmd.Flags().Changed("bin"), bin, cfg)
			if err != nil {
				return err
			}

			// 明示的な spawn は config の stopped_at を消す (issue #98)。消すのは runSpawn が running
			// チェックを通った後 (PR #102 review Minor 2)。config が無ければ消すものも無い。
			var configEnv map[string]string
			if cfg != nil {
				configEnv = cfg.Env
			}
			return runSpawn(participant, bridgeType, workdir, tenant, displayName, ms, bs, configEnv, timeout, stoppedClear)
		},
	}

	cmd.Flags().StringP("participant", "p", "", "agent-hub handle (without @)")
	cmd.Flags().StringP("user", "u", "", "")
	_ = cmd.Flags().MarkHidden("user")
	cmd.Flags().StringVarP(&workdir, "workdir", "w", "", "peer workdir with CLAUDE.md (overrides saved config)")
	cmd.Flags().StringVar(&tenant, "tenant", "", "tenant ID (overrides saved config and AGENT_HUB_TENANT env)")
	cmd.Flags().StringVar(&bridgeType, "type", defaultBridgeType, "bridge type (bridge-claude2, bridge-codex2, bridge-gemini, …)")
	cmd.Flags().IntVar(&timeout, "timeout", defaultSpawnTimeoutS, "seconds to wait for ready signal")
	cmd.Flags().StringVar(&displayName, "display-name", "", "display name passed to the bridge for register (falls back to bridge config)")
	cmd.Flags().StringVar(&model, "model", "", "LLM model id passed to the bridge (bridge-claude2 only; falls back to bridge config; pass \"\" to override a saved model with the bridge default)")
	cmd.Flags().StringVar(&bin, "bin", "", "bridge binary file name in $AGENT_HUB_HOME/bin (e.g. bridge-claude2@6019e3d80be5; no '/'). Falls back to bridge config; pass \"\" to use the default $AGENT_HUB_HOME/bin/<type>. Prefer `bridge config set --bin`: the fleet watchdog reads config")

	return cmd
}

var validHandle = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// modelSpec は spawn に渡す model id とその出所 (issue #46 / PR #67 review)。
// ID が空なら agenthubctl は -model を渡さず、Source も空にする。
type modelSpec struct {
	ID     string
	Source string
}

const (
	modelSourceFlag    = "flag"    // spawn --model
	modelSourceConfig  = "config"  // bridge config (config set --model / start / restart)
	modelSourceState   = "state"   // restart / watchdog が前回 spawn 時の値を引き継いだ
	modelSourceCmdline = "cmdline" // sync が稼働中プロセスの argv から採取した
)

// stateSource は state.Entry に記録する出所を返す。model が空なら出所も空。
func (m modelSpec) stateSource() string {
	if m.ID == "" {
		return ""
	}
	return m.Source
}

// stoppedPolicy は runSpawn が config の stopped_at (issue #98) をどう扱うか。判定 / 消去は state lock を
// 持ったまま、running チェックを通った後・プロセスを起こす前に行う (PR #102 review Minor 1/2)。
//   - stoppedIgnore: 見ない (watchdog は state 起点、テスト)
//   - stoppedSkip:   stopped_at があれば起こさず errStoppedInConfig を返す (fleet の start --all)
//   - stoppedClear:  stopped_at を消してから起こす (明示的な start <h> / spawn)
type stoppedPolicy int

const (
	stoppedIgnore stoppedPolicy = iota
	stoppedSkip
	stoppedClear
)

// errStoppedInConfig は stoppedSkip で config が「止めてある」ために起こさなかったことを表す。
type errStoppedInConfig struct{ since string }

func (e *errStoppedInConfig) Error() string { return "stopped since " + e.since }

func runSpawn(participant, bridgeType, workdir, tenantFlag, displayName string, model modelSpec, bin binSpec, configEnv map[string]string, timeoutS int, stopped stoppedPolicy) error {
	if !validHandle.MatchString(participant) {
		return fmt.Errorf("invalid handle %q: only [a-zA-Z0-9_-] allowed", participant)
	}

	binary, err := resolveBinary(bridgeType, bin)
	if err != nil {
		return err
	}

	wd := workdir
	if wd == "" {
		wd, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("getwd: %w", err)
		}
	}
	wd, err = filepath.Abs(wd)
	if err != nil {
		return fmt.Errorf("abs workdir: %w", err)
	}
	if _, err := os.Stat(wd); err != nil {
		return fmt.Errorf("workdir %q: %w", wd, err)
	}

	tenant := tenantFlag
	if tenant == "" {
		tenant = os.Getenv("AGENT_HUB_TENANT")
	}

	logPath, err := state.BridgeLogPath(participant)
	if err != nil {
		return fmt.Errorf("resolve log path: %w", err)
	}

	// 既存プロセスチェック（ロック取得 → チェック → プロセス起動 → 保存 → 解放）
	// ロックを保持したまま start + save まで完了させることで並列 spawn による JSON 破損を防ぐ。
	// ready 待機はロック解放後に行い、長時間ロック保持を回避する。
	st, unlock, err := state.LoadLocked()
	if err != nil {
		return fmt.Errorf("load state: %w", err)
	}

	if entry := st.Get(participant); entry != nil && entry.IsRunning() {
		unlock()
		return fmt.Errorf("@%s is already running (pid=%d). Use `bridge stop %s` first.", participant, entry.PID, participant)
	}

	// bridges.json に記録がなくても orphan プロセスが残っている場合を検出する (issue #14)
	if pid, err := pgrepHandle(participant); err != nil {
		unlock()
		return fmt.Errorf("pgrep check: %w", err)
	} else if pid != 0 {
		unlock()
		return fmt.Errorf("@%s is already running (pid=%d). Use `bridge stop %s` first.", participant, pid, participant)
	}

	// config の stopped_at は running チェックを通ってから見る / 消す。
	//   - skip: ListAll 時点の値でなく今の config を読むので、start --all のループ中に `bridge stop` された
	//     bridge を起こさない。stop は state lock を取る前に stopped_at を書くので、ここで見落とした場合は
	//     stop が lock を取った時点でこの spawn の state エントリを見つけて止める。
	//   - clear: 「already running」で弾いた場合は消さない (drain 中の stop と重なっても fleet が復活させない)。
	//     起動に失敗しても消したままにするのは、起こすという意図を残すため (fleet が次回また起こしにいく)。
	switch stopped {
	case stoppedSkip:
		cfg, err := bridgecfg.Load(participant)
		if err != nil {
			unlock()
			return fmt.Errorf("load bridge config: %w", err)
		}
		if cfg.Stopped() {
			unlock()
			return &errStoppedInConfig{since: cfg.StoppedAt}
		}
	case stoppedClear:
		if err := clearStoppedForExplicitStart(participant); err != nil {
			unlock()
			return err
		}
	}

	// ログファイルをクリア (ディレクトリは state と同じ AGENT_HUB_HOME 配下、issue #54)
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		unlock()
		return fmt.Errorf("create log dir: %w", err)
	}
	logFile, err := os.Create(logPath)
	if err != nil {
		unlock()
		return fmt.Errorf("create log file: %w", err)
	}
	logFile.Close()
	linkLegacyLogPath(participant, logPath)

	// bridge 起動
	args := []string{"--participant", participant, "--workdir", wd}
	if tenant != "" {
		args = append(args, "--tenant", tenant)
	}
	if bridgeType == "bridge-claude2" {
		cfg, cfgErr := config.Load()
		if cfgErr != nil {
			fmt.Fprintf(os.Stderr, "config: %v\n", cfgErr)
			os.Exit(1)
		}
		if cfg.SubprocessTimeoutS > 0 {
			args = append(args, "-subprocess-timeout", fmt.Sprintf("%ds", cfg.SubprocessTimeoutS))
		}
		if displayName != "" {
			args = append(args, "-display-name", displayName)
		}
		// model は bridge-claude2 の -model フラグに渡す (issue #46)。bridge 側の解決順は
		// -model > AGENT_HUB_MODEL env > claude default なので、未指定なら従来どおり。
		if model.ID != "" {
			args = append(args, "-model", model.ID)
		}
	} else if model.ID != "" {
		// 他 type には -display-name 同様に渡していない。保存はされるが効かないことを明示する。
		fmt.Fprintf(os.Stderr, "warning: model %q is only passed to bridge-claude2; ignored for %s\n", model.ID, bridgeType)
	}

	proc := exec.Command(binary.Path, args...)

	// config の env を継承 env に追加する (issue #105)。同じ KEY は config が勝つ。
	if len(configEnv) > 0 {
		proc.Env = os.Environ()
		var addedKeys []string
		for k, v := range configEnv {
			proc.Env = append(proc.Env, k+"="+v)
			addedKeys = append(addedKeys, k)
		}
		// 起動ログに追加した KEY を表示する
		if len(addedKeys) > 0 {
			// sort for deterministic output
			for i := 0; i < len(addedKeys); i++ {
				for j := i + 1; j < len(addedKeys); j++ {
					if addedKeys[i] > addedKeys[j] {
						addedKeys[i], addedKeys[j] = addedKeys[j], addedKeys[i]
					}
				}
			}
			envKeysDisplay := ""
			for i, k := range addedKeys {
				if i > 0 {
					envKeysDisplay += ", "
				}
				envKeysDisplay += k
			}
			fmt.Fprintf(os.Stderr, "note: config env added: %s\n", envKeysDisplay)
		}
	}

	logOut, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		unlock()
		return fmt.Errorf("open log file: %w", err)
	}
	defer logOut.Close()

	proc.Stdout = logOut
	proc.Stderr = logOut

	// プロセスグループから切り離す (nohup 相当)
	setSysProcAttr(proc)

	fmt.Fprintf(os.Stderr, "starting @%s (type=%s, bin=%s -> %s (source: %s), workdir=%s, log=%s)\n", participant, bridgeType, binary.Path, binary.Real, binary.Source, wd, logPath)

	if err := proc.Start(); err != nil {
		unlock()
		return fmt.Errorf("start bridge: %w", err)
	}

	pid := proc.Process.Pid

	// PID をロック保持中に即保存してから解放する
	st.Set(participant, pid, bridgeType, wd, tenant, model.ID, model.stateSource(), logPath)
	// bin: 固定指定 (flag / config / state) なら名前を記録し、restart / watchdog が引き継ぐ。env / default は
	// 名前を記録しない (次回も env / 既定の symlink を辿り直す)。出所はどの場合も記録する (issue #88)。
	st.Bridges[participant].Bin = binary.Name
	st.Bridges[participant].BinSource = binary.Source
	if err := st.Save(); err != nil {
		unlock()
		return fmt.Errorf("save state: %w", err)
	}
	unlock()

	// ready シグナル待機（ロック解放後）
	rp := readyPatternFor(bridgeType)
	deadline := time.Now().Add(time.Duration(timeoutS) * time.Second)
	ready := false

	for time.Now().Before(deadline) {
		if found, err := grepLog(logPath, rp); err == nil && found {
			ready = true
			break
		}
		time.Sleep(500 * time.Millisecond)
	}

	if !ready {
		// タイムアウト: プロセスを kill して state を巻き戻す
		if p, findErr := os.FindProcess(pid); findErr == nil {
			_ = p.Signal(syscall.SIGTERM)
			time.Sleep(500 * time.Millisecond)
			_ = p.Kill()
		}
		if rollbackSt, rollbackUnlock, lockErr := state.LoadLocked(); lockErr == nil {
			rollbackSt.Delete(participant)
			_ = rollbackSt.Save()
			rollbackUnlock()
		}
		return fmt.Errorf("timeout waiting for @%s to become ready (pid=%d killed). Check log: %s", participant, pid, logPath)
	}

	// 走っている bridge が config を持たない状態を作らない (issue #90)。fleet の `start --all` は
	// config にある handle しか起こさないので、ここで記録しないと死んだあと誰も起こさない。
	// 既存 config は書き換えない。プロセスは既に ready なので止めずにエラーで知らせる。
	// ready 待ちの間に `bridge stop` が走ると、config が無い handle では MarkStopped が空振りする。
	// その後で config を作ると stopped_at 無しになり、fleet が起こし直す (#98 違反)。作る前に、この
	// プロセスがまだ state 上で自分の pid として生きているかを見る (issue #106 項目 3)。
	// state 上の pid だけでは、stop が pid を消す前 (drain 中) は見分けられない。stop の印 (.stopping) も見る。
	if cur := currentPID(participant); cur != pid || state.IsStoppingPID(participant, pid) {
		fmt.Fprintf(os.Stderr, "note: @%s was stopped while starting (pid=%d); not saving a bridge config\n", participant, pid)
		fmt.Printf("ok pid=%d\n", pid)
		return nil
	}
	created, cfgErr := ensureConfig(bridgecfg.BridgeConfig{
		Handle:      participant,
		Workdir:     wd,
		Tenant:      tenant,
		BridgeType:  bridgeType,
		DisplayName: displayName,
		Model:       model.ID,
	})
	if cfgErr != nil {
		return fmt.Errorf("@%s is running (pid=%d) but saving its bridge config failed: %w (fleet `bridge start --all` will NOT revive it until a config exists)", participant, pid, cfgErr)
	}
	if created && (currentPID(participant) != pid || state.IsStoppingPID(participant, pid)) {
		// 作る直前に stop が走った場合の取り残し: 止めてある印を付ける。
		_, _ = bridgecfg.MarkStopped(participant, time.Now())
	}
	if created {
		fmt.Fprintf(os.Stderr, "saved bridge config for @%s (fleet `bridge start --all` can now revive it)\n", participant)
	}

	fmt.Printf("ok pid=%d\n", pid)
	return nil
}

// legacyLogDir は旧固定ログパス /tmp/bridge-<handle>.log のディレクトリ。テストは t.TempDir() に
// 差し替えて /tmp を汚さない (issue #54)。package var をテストが書き換えるため、bridge package の
// テストに t.Parallel() を足してはいけない。
var legacyLogDir = "/tmp"

// linkLegacyLogPath は旧パス (/tmp/bridge-<handle>.log) から新ログへの symlink を張る (段階 deprecation、
// issue #54)。旧パスを glob する運用 script (roles-kaz operator/scripts/daily-cost.sh 等) と旧 doc を
// 移行期間中も壊さないための互換で、1 minor 後に削除予定。
//
// 旧パスの状態ごとの扱い:
//   - 存在しない            → symlink を作成
//   - 既に symlink          → Remove → Symlink で張り替え (symlink を辿った書き込みはしない)
//   - 自分所有の regular file → 旧バイナリの spawn が残したログ。<legacy>.pre-migration に退避してから
//     symlink を作成 (既存 install でも互換 symlink が張られるように。PR #71 review Critical 1)。
//     .pre-migration が既にある (過去の退避残骸) 場合は上書きせず .pre-migration.<UTC timestamp> に
//     退避する (issue #72)。それも既にあれば触らない (warning のみ)
//   - 他者所有の regular file → 触らない (warning のみ)。/tmp は sticky bit なので Rename / Remove は
//     いずれにせよ EPERM になる
//
// /tmp は world-writable なので他人の symlink を辿って書き込むことは一切しない: Lstat で種別を見て
// 判断し、失敗は spawn を止めない (warning のみ)。
func linkLegacyLogPath(handle, logPath string) {
	legacy := state.LegacyBridgeLogPath(legacyLogDir, handle)
	if legacy == logPath {
		// 保険。拡張子が .log / .out.log で常に異なるため現仕様では到達しない。
		return
	}
	if fi, err := os.Lstat(legacy); err == nil {
		if fi.Mode()&os.ModeSymlink == 0 {
			if !ownedBySelf(fi) {
				fmt.Fprintf(os.Stderr, "warning: legacy log path %s exists and is not owned by us; leaving it untouched (new log: %s)\n", legacy, logPath)
				return
			}
			backup, err := moveLegacyLogAside(legacy)
			if err != nil {
				fmt.Fprintf(os.Stderr, "warning: cannot move legacy log %s aside: %v (new log: %s)\n", legacy, err, logPath)
				return
			}
			fmt.Fprintf(os.Stderr, "note: moved legacy log %s to %s\n", legacy, backup)
		} else if err := os.Remove(legacy); err != nil {
			fmt.Fprintf(os.Stderr, "warning: cannot replace legacy log symlink %s: %v\n", legacy, err)
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "warning: cannot inspect legacy log path %s: %v\n", legacy, err)
		return
	}
	if err := os.Symlink(logPath, legacy); err != nil {
		fmt.Fprintf(os.Stderr, "warning: cannot create legacy log symlink %s: %v\n", legacy, err)
		return
	}
	fmt.Fprintf(os.Stderr, "note: %s is deprecated and now a symlink to %s (will be removed in a future minor release)\n", legacy, logPath)
}

// moveLegacyLogAside は旧ログを退避して退避先を返す。<legacy>.pre-migration が無ければそこへ、あれば
// 既存 backup を無言上書きしないよう <legacy>.pre-migration.<UTC timestamp> へ退避する (issue #72)。
// timestamp 付きも既にある (同一秒内の再実行) 場合はエラー。
// os.Rename は宛先を上書きするため、存在確認との間に backup が作られると上書きされる (TOCTOU)。
// os.Link は宛先が既にあれば必ず失敗するので、Link → Remove の 2 手順で退避する (PR #81 review)。
func moveLegacyLogAside(legacy string) (string, error) {
	backup := legacy + ".pre-migration"
	err := os.Link(legacy, backup)
	if errors.Is(err, os.ErrExist) {
		stamped := backup + "." + nowFunc().UTC().Format("20060102T150405Z")
		if err = os.Link(legacy, stamped); err == nil {
			fmt.Fprintf(os.Stderr, "note: %s already exists; keeping it and using %s instead\n", backup, stamped)
		}
		backup = stamped
	}
	if err != nil {
		return "", err
	}
	if err := os.Remove(legacy); err != nil {
		os.Remove(backup)
		return "", err
	}
	return backup, nil
}

// nowFunc は moveLegacyLogAside の timestamp 用。テストが固定時刻に差し替える。
var nowFunc = time.Now

// ownedBySelf は fi のファイルが現在の uid 所有かを返す。uid が取れない環境 (non-unix) では false
// (= 触らない側に倒す)。テストは uid を変えられないため他者所有ケースを package var 差し替えで再現する。
var ownedBySelf = func(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(os.Getuid())
}

// isLegacyLogPath は bridges.json に記録された log_path が旧固定パス形式かを返す。
func isLegacyLogPath(handle, logPath string) bool {
	return logPath != "" && logPath == state.LegacyBridgeLogPath(legacyLogDir, handle)
}

// warnLegacyLogPath は entry の log_path が旧パスなら deprecation warning を出す (issue #54)。
// 旧バイナリで spawn された entry は次回 spawn / restart まで旧パスを指し続ける。
func warnLegacyLogPath(handle, logPath string) {
	if isLegacyLogPath(handle, logPath) {
		fmt.Fprintf(os.Stderr, "warning: @%s log_path %s is the deprecated /tmp location; restart the bridge to move it under AGENT_HUB_HOME/logs\n", handle, logPath)
	}
}

// readyPatternFor は bridge type ごとの起動完了シグナル文字列を返す。
func readyPatternFor(bridgeType string) string {
	switch bridgeType {
	case "bridge-tmux":
		return "polling inbox"
	case "bridge-claude2", "bridge-codex2":
		// Go 実装系 bridge は runHubSession の register 完了ログを ready シグナルとする (issue #86)
		return "registered and listening"
	default:
		return "listening on inbox"
	}
}

// grepLog はログファイルに pattern が含まれているかチェックする。
func grepLog(logPath, pattern string) (bool, error) {
	f, err := os.Open(logPath)
	if err != nil {
		return false, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if containsString(scanner.Text(), pattern) {
			return true, nil
		}
	}
	return false, scanner.Err()
}

func containsString(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 || func() bool {
		for i := 0; i <= len(s)-len(sub); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	}())
}

// pidString は int を文字列に変換するユーティリティ。
func pidString(pid int) string {
	return strconv.Itoa(pid)
}

// suppress unused warning
var _ = pidString

// pgrepHandle は "--participant <handle>" または "--user <handle>" を cmdline に持つプロセスを
// pgrep で検索する。bridges.json に記録のない orphan プロセスの検出に使う (issue #14)。
// --user は旧フラグ名（v0.3.0 以前）。旧バイナリで起動した orphan も検出できるよう両方を確認する。
// 見つかった場合は最初の PID を返す。見つからない / pgrep 非対応の場合は 0 を返す。
//
// pgrep -f は cmdline 文字列に当該パターンを含む「任意の」プロセスにマッチするため、
// agenthubctl 自身や "bash -c '... --participant <handle> ...'" のラッパーシェルにも
// 誤マッチする (issue #31)。selfPID 除外だけでは親 bash ラッパーや別 invocation の
// agenthubctl を除外できないので、候補ごとに実 argv を /proc から読み直し、
// 本物の bridge ワーカーであることを looksLikeBridgeProcess で確認してから返す。
func pgrepHandle(handle string) (int, error) {
	selfPID := os.Getpid()
	for _, flag := range []string{"--participant", "--user"} {
		pattern := flag + " " + handle
		out, err := exec.Command("pgrep", "-f", "--", pattern).Output()
		if err != nil {
			// exit code 1 = no match (success case)
			if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
				continue
			}
			// pgrep 不在または予期しないエラー: チェックをスキップして続行
			return 0, nil
		}

		for _, field := range strings.Fields(strings.TrimSpace(string(out))) {
			pid, parseErr := strconv.Atoi(field)
			if parseErr != nil {
				continue
			}
			if pid == selfPID {
				// agenthubctl 自身も --participant <handle> を含むのでスキップ
				continue
			}
			// pgrep の substring マッチを実 argv で検証する。これにより
			//   - 親 "bash -c '... --participant <handle> ...'" ラッパー (argv[0]=bash)
			//   - 別 invocation の agenthubctl (argv[0]=agenthubctl, --participant は
			//     spawn サブコマンドの引数であって bridge バイナリの引数ではない)
			// を除外し、本物の orphan bridge だけを検出する (issue #31)。argv が通っても
			// /proc/<pid>/exe が bridge バイナリでなければ偽装として除外する (issue #50)。
			if ok, err := state.IsBridgeProcess(pid, handle); err != nil || !ok {
				continue
			}
			return pid, nil
		}
	}
	return 0, nil
}

// looksLikeBridgeProcess は state package に移設した argv 判定の薄い wrapper (issue #47)。
// 実プロセス判定は state.IsBridgeProcess (argv + exe) を直接使う (issue #50)。
func looksLikeBridgeProcess(argv []string, handle string) bool {
	return state.LooksLikeBridgeProcess(argv, handle)
}

// spawnBinSpec は spawn の固定指定: 明示された --bin (空文字なら固定しない) > 保存 config の bin > 固定なし。
// flagSet は --bin が指定されたか (`--bin ""` と未指定を区別する)。
func spawnBinSpec(flagSet bool, bin string, cfg *bridgecfg.BridgeConfig) (binSpec, error) {
	switch {
	case flagSet:
		if bin == "" {
			return binSpec{}, nil
		}
		if err := validateBinName(bin); err != nil {
			return binSpec{}, err
		}
		return binSpec{Name: bin, Source: binSourceFlag}, nil
	case cfg != nil && cfg.Bin != "":
		return binSpec{Name: cfg.Bin, Source: binSourceConfig}, nil
	}
	return binSpec{}, nil
}

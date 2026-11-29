// config_cmd.go — bridge config set/get/list/delete subcommands
package bridge

import (
	"fmt"
	"os"
	"path/filepath"
	"text/tabwriter"

	"github.com/kishibashi3/agent-hub-control/internal/bridgecfg"
	"github.com/kishibashi3/agent-hub-control/internal/state"
	"github.com/spf13/cobra"
)

func NewConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Manage per-bridge saved configuration",
	}
	cmd.AddCommand(
		newConfigSetCmd(),
		newConfigGetCmd(),
		newConfigListCmd(),
		newConfigDeleteCmd(),
	)
	return cmd
}

func newConfigSetCmd() *cobra.Command {
	var (
		workdir     string
		tenant      string
		bridgeType  string
		displayName string
		model       string
		bin         string
		envs        []string
		unsetEnvs   []string
	)

	cmd := &cobra.Command{
		Use:   "set <handle>",
		Short: "Save defaults for a bridge handle",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			handle := args[0]
			if !validHandle.MatchString(handle) {
				return fmt.Errorf("invalid handle %q: only [a-zA-Z0-9_-] allowed", handle)
			}

			// Load existing config so we only overwrite fields that are explicitly set.
			existing, err := bridgecfg.Load(handle)
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}
			if existing == nil {
				existing = &bridgecfg.BridgeConfig{Handle: handle}
			}

			if workdir != "" {
				existing.Workdir = workdir
			}
			if tenant != "" {
				existing.Tenant = tenant
			}
			if bridgeType != "" {
				existing.BridgeType = bridgeType
			}
			if displayName != "" {
				existing.DisplayName = displayName
			}
			// model は明示指定 (Changed) で判定する: `--model ""` で保存値を消して bridge default に戻せる
			// (PR #67 review Minor 2)。
			if cmd.Flags().Changed("model") {
				existing.Model = model
			}
			// bin も Changed で判定する: `--bin ""` で固定を外して既定の $BIN/<type> に戻す (issue #88)。
			if cmd.Flags().Changed("bin") {
				if bin != "" {
					if err := validateBinName(bin); err != nil {
						return err
					}
					warnBinMissing(bin)
				}
				existing.Bin = bin
			}

			// env の追加 / 削除 (issue #105)
			if len(envs) > 0 || len(unsetEnvs) > 0 {
				if existing.Env == nil {
					existing.Env = make(map[string]string)
				}
				for _, kv := range envs {
					k, v, err := parseEnvKeyValue(kv)
					if err != nil {
						return err
					}
					existing.Env[k] = v
				}
				for _, k := range unsetEnvs {
					if err := validateEnvKey(k); err != nil {
						return err
					}
					delete(existing.Env, k)
				}
				// map が空になったら omitempty で JSON から消えるよう nil にする
				if len(existing.Env) == 0 {
					existing.Env = nil
				}
			}

			if err := bridgecfg.Save(existing); err != nil {
				return fmt.Errorf("save config: %w", err)
			}
			fmt.Printf("saved config for @%s\n", handle)
			return nil
		},
	}

	cmd.Flags().StringVarP(&workdir, "workdir", "w", "", "default workdir for this bridge")
	cmd.Flags().StringVar(&tenant, "tenant", "", "default tenant ID")
	cmd.Flags().StringVar(&bridgeType, "type", "", "bridge type (default: bridge-claude2)")
	cmd.Flags().StringVar(&displayName, "display-name", "", "display name passed on spawn")
	cmd.Flags().StringVar(&model, "model", "", "LLM model id passed on spawn (bridge-claude2 only; pass \"\" to clear)")
	cmd.Flags().StringVar(&bin, "bin", "", "bridge binary file name in $AGENT_HUB_HOME/bin used by spawn / start / restart / watchdog (e.g. bridge-claude2@6019e3d80be5; no '/'; pass \"\" to clear and use the default $AGENT_HUB_HOME/bin/<type>)")
	cmd.Flags().StringArrayVar(&envs, "env", nil, "add or update environment variable (KEY=VALUE; repeatable)")
	cmd.Flags().StringArrayVar(&unsetEnvs, "unset-env", nil, "remove environment variable (KEY; repeatable)")
	return cmd
}

func newConfigGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <handle>",
		Short: "Show saved config for a bridge handle",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			cfg, err := bridgecfg.Load(args[0])
			if err != nil {
				return err
			}
			if cfg == nil {
				return fmt.Errorf("no config saved for @%s", args[0])
			}
			bridgeType := cfg.BridgeType
			if bridgeType == "" {
				bridgeType = defaultBridgeType
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintf(w, "handle\t%s\n", cfg.Handle)
			fmt.Fprintf(w, "workdir\t%s\n", cfg.Workdir)
			fmt.Fprintf(w, "tenant\t%s\n", cfg.Tenant)
			fmt.Fprintf(w, "type\t%s\n", bridgeType)
			fmt.Fprintf(w, "display_name\t%s\n", cfg.DisplayName)
			fmt.Fprintf(w, "model\t%s\n", configModelDisplay(cfg.Model))
			fmt.Fprintf(w, "bin\t%s\n", configBinDisplay(cfg.Bin))
			fmt.Fprintf(w, "state\t%s\n", configStateDisplay(cfg))
			if len(cfg.Env) > 0 {
				fmt.Fprintf(w, "env\t%s\n", configEnvDisplay(cfg.Env))
			}
			return w.Flush()
		},
	}
}

func newConfigListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List all saved bridge configs",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			cfgs, err := bridgecfg.ListAll()
			if err != nil {
				return err
			}
			if len(cfgs) == 0 {
				fmt.Println("no bridge configs saved")
				return nil
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "HANDLE\tSTATE\tTYPE\tTENANT\tMODEL\tBIN\tENV\tWORKDIR\tDISPLAY_NAME")
			for _, cfg := range cfgs {
				bridgeType := cfg.BridgeType
				if bridgeType == "" {
					bridgeType = defaultBridgeType
				}
				envDisplay := configEnvDisplay(cfg.Env)
				if envDisplay == "" {
					envDisplay = "-"
				}
				fmt.Fprintf(w, "@%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					cfg.Handle, configStateDisplay(cfg), bridgeType, cfg.Tenant, configModelDisplay(cfg.Model), configBinDisplay(cfg.Bin), envDisplay, cfg.Workdir, cfg.DisplayName)
			}
			return w.Flush()
		},
	}
}

// configStateDisplay は config の desired state 表示 (issue #98): stopped_at が無ければ "run"
// (fleet が起こす)、あれば "stopped since <時刻>" (fleet は起こさない)。
func configStateDisplay(cfg *bridgecfg.BridgeConfig) string {
	if cfg.Stopped() {
		return "stopped since " + cfg.StoppedAt
	}
	return "run"
}

// configModelDisplay は config 表示用: 未設定は "(unset)"。
func configModelDisplay(model string) string {
	if model == "" {
		return "(unset)"
	}
	return model
}

// configBinDisplay は config 表示用: 未設定は "(default)" (= $BIN/<type>、移行期間は env が優先)。
func configBinDisplay(bin string) string {
	if bin == "" {
		return "(default)"
	}
	return bin
}

// configEnvDisplay は config 表示用: KEY=VALUE を カンマ区切りで表示する (issue #105)。
func configEnvDisplay(env map[string]string) string {
	if len(env) == 0 {
		return ""
	}
	var pairs []string
	for k, v := range env {
		pairs = append(pairs, k+"="+v)
	}
	// sort for deterministic output
	for i := 0; i < len(pairs); i++ {
		for j := i + 1; j < len(pairs); j++ {
			if pairs[i] > pairs[j] {
				pairs[i], pairs[j] = pairs[j], pairs[i]
			}
		}
	}
	result := ""
	for i, p := range pairs {
		if i > 0 {
			result += ", "
		}
		result += p
	}
	return result
}

// warnBinMissing は config set --bin の値が今の $BIN に無いときに warning を出す。deploy 前に config を
// 書く順序もありうるのでエラーにはしない (起動時の resolveBinary が検査する)。
func warnBinMissing(bin string) {
	dir, err := state.BinDir()
	if err != nil {
		return
	}
	p := filepath.Join(dir, bin)
	if _, err := checkBridgeBinary(p); err != nil {
		fmt.Fprintf(os.Stderr, "warning: %s: %v (saved anyway; spawn will fail until it is fixed)\n", p, err)
	}
}

// modelDisplay は state 表示用 (list / status 全件表)。空は「agenthubctl が -model を渡していない」
// という事実だけを示す。実効 model は bridge 側が AGENT_HUB_MODEL env か内蔵 default で解決するため、
// agenthubctl からは観測できず "(default)" と断定しない (PR #67 review)。
func modelDisplay(model string) string {
	if model == "" {
		return "(not passed)"
	}
	return model
}

// modelDetail は status <handle> 用: model id と出所、または未指定時の解決先の説明。
func modelDetail(model, source string) string {
	if model == "" {
		return "(not passed; bridge resolves AGENT_HUB_MODEL env or its default)"
	}
	if source == "" {
		return model
	}
	return fmt.Sprintf("%s (source: %s)", model, source)
}

func newConfigDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <handle>",
		Short: "Remove saved config for a bridge handle",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if err := bridgecfg.Delete(args[0]); err != nil {
				return err
			}
			fmt.Printf("deleted config for @%s\n", args[0])
			return nil
		},
	}
}

// parseEnvKeyValue parses KEY=VALUE and validates KEY format (issue #105).
func parseEnvKeyValue(kv string) (string, string, error) {
	parts := splitOnFirst(kv, '=')
	if len(parts) != 2 {
		return "", "", fmt.Errorf("env must be KEY=VALUE (got %q)", kv)
	}
	k, v := parts[0], parts[1]
	if err := validateEnvKey(k); err != nil {
		return "", "", err
	}
	return k, v, nil
}

// validateEnvKey checks that KEY is [A-Za-z_][A-Za-z0-9_]* (issue #105).
func validateEnvKey(k string) error {
	if k == "" {
		return fmt.Errorf("env key cannot be empty")
	}
	for i, r := range k {
		if i == 0 {
			if !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '_') {
				return fmt.Errorf("env key %q must start with [A-Za-z_]", k)
			}
		} else {
			if !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_') {
				return fmt.Errorf("env key %q contains invalid character %q (only [A-Za-z0-9_] allowed)", k, r)
			}
		}
	}
	return nil
}

// splitOnFirst splits s on the first occurrence of sep.
func splitOnFirst(s string, sep rune) []string {
	for i, r := range s {
		if r == sep {
			return []string{s[:i], s[i+1:]}
		}
	}
	return []string{s}
}

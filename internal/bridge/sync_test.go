package bridge

import (
	"testing"

	"github.com/kishibashi3/agent-hub-control/internal/bridgecfg"
	"github.com/kishibashi3/agent-hub-control/internal/state"
)

// TestParseBridgeCmdlineModel: orphan 取り込みが spawn の "-model <id>" を Entry.Model に復元できる (issue #46)。
// spawn は "-model" で渡すが、手動起動の "--model" も Go flag では同義なので両方拾う。
func TestParseBridgeCmdlineModel(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"spawn form -model", []string{"/x/bridge-claude2", "--participant", "a", "--workdir", "/w", "--tenant", "t", "-model", "m1"}, "m1"},
		{"manual form --model", []string{"bridge-claude2", "--participant", "a", "--model", "m2"}, "m2"},
		{"no model", []string{"bridge-claude2", "--participant", "a", "--workdir", "/w"}, ""},
		{"trailing -model without value is ignored", []string{"bridge-claude2", "--participant", "a", "-model"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handle, workdir, tenant, bridgeType, model := parseBridgeCmdline(tc.args)
			if handle != "a" {
				t.Errorf("handle = %q, want a", handle)
			}
			if model != tc.want {
				t.Errorf("model = %q, want %q (workdir=%q tenant=%q type=%q)", model, tc.want, workdir, tenant, bridgeType)
			}
		})
	}
}

// TestPinnedArgv0 は固定した build の argv[0] ($BIN/<type>@<rev>) から type を戻し、Bin を拾う (issue #108)。
func TestPinnedArgv0(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENT_HUB_HOME", home)
	pinned := home + "/bin/bridge-claude2@abc123"
	_, _, _, typ, _ := parseBridgeCmdline([]string{pinned, "--participant", "a"})
	if typ != "bridge-claude2" {
		t.Errorf("type = %q, want bridge-claude2", typ)
	}
	cases := []struct{ argv0, want string }{
		{pinned, "bridge-claude2@abc123"},
		{home + "/bin/bridge-claude2", ""},
		{"/elsewhere/bridge-claude2@abc123", ""},
		{"bridge-claude2@abc123", ""},
		{home + "/bin/sub/bridge-claude2@abc123", ""},
	}
	for _, tc := range cases {
		if got := pinnedBinFromArgv0(tc.argv0); got != tc.want {
			t.Errorf("pinnedBinFromArgv0(%q) = %q, want %q", tc.argv0, got, tc.want)
		}
	}
}

// config があり bin が無い orphan は BinSource=state になり、restart が固定を引き継ぐ (PR #113 review 指摘 1)。
func TestOrphanBinSourceKeepsPinOnRestart(t *testing.T) {
	o := orphanEntry{handle: "a", bin: "bridge-claude2@abc"}
	cases := []struct {
		name    string
		cfg     *bridgecfg.BridgeConfig
		wantSrc string
		wantPin string
	}{
		{"config 無し (sync が bin 入りで作る)", nil, binSourceConfig, "bridge-claude2@abc"},
		{"config あり bin 無し", &bridgecfg.BridgeConfig{Handle: "a"}, binSourceState, "bridge-claude2@abc"},
		{"config の bin が同じ", &bridgecfg.BridgeConfig{Handle: "a", Bin: "bridge-claude2@abc"}, binSourceConfig, "bridge-claude2@abc"},
		{"config の bin が別", &bridgecfg.BridgeConfig{Handle: "a", Bin: "bridge-claude2@zzz"}, binSourceState, "bridge-claude2@zzz"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := orphanBinSource(o, tc.cfg)
			if src != tc.wantSrc {
				t.Errorf("source = %q, want %q", src, tc.wantSrc)
			}
			e := &state.Entry{Bin: o.bin, BinSource: src}
			if got := pinFromConfigOrState(e, tc.cfg).Name; got != tc.wantPin {
				t.Errorf("pin = %q, want %q", got, tc.wantPin)
			}
		})
	}
	if got := orphanBinSource(orphanEntry{handle: "a"}, nil); got != "" {
		t.Errorf("bin 無しの source = %q, want empty", got)
	}
}

// 1 回限りの --bin (flag) は config に写さない (指摘 2)。
func TestStateConfigBin(t *testing.T) {
	for src, want := range map[string]string{
		binSourceFlag: "", binSourceEnv: "", binSourceDefault: "",
		binSourceConfig: "b@1", binSourceState: "b@1",
	} {
		if got := stateConfigBin(&state.Entry{Bin: "b@1", BinSource: src}); got != want {
			t.Errorf("stateConfigBin(%s) = %q, want %q", src, got, want)
		}
	}
}

// missingConfigs: orphan は Bin を写し、config のある handle は対象外 (指摘 4)。
func TestMissingConfigsBin(t *testing.T) {
	t.Setenv("AGENT_HUB_HOME", t.TempDir())
	if err := bridgecfg.Save(&bridgecfg.BridgeConfig{Handle: "have", Workdir: "/w", BridgeType: "bridge-claude2"}); err != nil {
		t.Fatal(err)
	}
	st := &state.State{Bridges: map[string]*state.Entry{}}
	got, err := missingConfigs(st, []orphanEntry{
		{handle: "have", bin: "bridge-claude2@x", workdir: "/w", bridgeType: "bridge-claude2"},
		{handle: "new", bin: "bridge-claude2@abc", workdir: "/w", bridgeType: "bridge-claude2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Handle != "new" || got[0].Bin != "bridge-claude2@abc" || got[0].BridgeType != "bridge-claude2" {
		t.Errorf("missingConfigs = %+v", got)
	}
}

// 修正前に "@<rev>" 入りで記録された state / config を検出する (指摘 3)。
func TestFindPinnedTypeRecords(t *testing.T) {
	t.Setenv("AGENT_HUB_HOME", t.TempDir())
	for _, c := range []*bridgecfg.BridgeConfig{
		{Handle: "bad", Workdir: "/w", BridgeType: "bridge-claude2@abc"},
		{Handle: "ok", Workdir: "/w", BridgeType: "bridge-claude2"},
	} {
		if err := bridgecfg.Save(c); err != nil {
			t.Fatal(err)
		}
	}
	st := &state.State{Bridges: map[string]*state.Entry{
		"s1": {Handle: "s1", BridgeType: "bridge-claude2@abc"},
		"s2": {Handle: "s2", BridgeType: "bridge-claude2"},
	}}
	hs, cs, err := findPinnedTypeRecords(st)
	if err != nil {
		t.Fatal(err)
	}
	if len(hs) != 1 || hs[0] != "s1" || len(cs) != 1 || cs[0].Handle != "bad" {
		t.Errorf("hs=%v cs=%v", hs, cs)
	}
	if stripPinnedRev("bridge-claude2@abc") != "bridge-claude2" {
		t.Error("stripPinnedRev")
	}
}

// dead entry の type に "@<rev>" があっても sync は panic しない (再レビュー 1)。
func TestRunSyncDeadEntryWithPinnedType(t *testing.T) {
	t.Setenv("AGENT_HUB_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	st.Bridges["d"] = &state.Entry{Handle: "d", PID: 999999, BridgeType: "bridge-claude2@abc"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := runSync(false); err != nil {
		t.Fatal(err)
	}
}

// config の無い稼働中 entry から作る config の type に "@<rev>" を残さない (再レビュー 2)。
func TestMissingConfigsStripsRevFromState(t *testing.T) {
	t.Setenv("AGENT_HUB_HOME", t.TempDir())
	cmd, _ := startTermDelayProc(t, "rev_strip_test_c41", "0")
	st := &state.State{Bridges: map[string]*state.Entry{
		"rev_strip_test_c41": {Handle: "rev_strip_test_c41", PID: cmd.Process.Pid, Workdir: "/w", BridgeType: "bridge-claude2@abc"},
	}}
	got, err := missingConfigs(st, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].BridgeType != "bridge-claude2" {
		t.Errorf("missingConfigs = %+v", got)
	}
}

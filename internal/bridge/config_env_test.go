package bridge

import (
	"reflect"
	"strings"
	"testing"

	"github.com/kishibashi3/agent-hub-control/internal/bridgecfg"
)

// TestConfigSetEnv は `config set --env` で環境変数を追加できることを確認する (issue #105)。
func TestConfigSetEnv(t *testing.T) {
	isolateConfigAndState(t)
	handle := "test-env"

	// 初回 config set --env
	cmd := NewConfigCmd()
	cmd.SetArgs([]string{"set", handle, "--env", "FOO=bar", "--env", "BAZ=qux"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("config set: %v", err)
	}

	cfg, err := bridgecfg.Load(handle)
	if err != nil || cfg == nil {
		t.Fatalf("load: %v %v", cfg, err)
	}
	want := map[string]string{"FOO": "bar", "BAZ": "qux"}
	if !reflect.DeepEqual(cfg.Env, want) {
		t.Errorf("env = %v, want %v", cfg.Env, want)
	}

	// 追加
	cmd = NewConfigCmd()
	cmd.SetArgs([]string{"set", handle, "--env", "NEW=value"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("config set: %v", err)
	}

	cfg, err = bridgecfg.Load(handle)
	if err != nil || cfg == nil {
		t.Fatalf("load: %v %v", cfg, err)
	}
	want = map[string]string{"FOO": "bar", "BAZ": "qux", "NEW": "value"}
	if !reflect.DeepEqual(cfg.Env, want) {
		t.Errorf("env = %v, want %v", cfg.Env, want)
	}

	// 上書き
	cmd = NewConfigCmd()
	cmd.SetArgs([]string{"set", handle, "--env", "FOO=updated"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("config set: %v", err)
	}

	cfg, err = bridgecfg.Load(handle)
	if err != nil || cfg == nil {
		t.Fatalf("load: %v %v", cfg, err)
	}
	want = map[string]string{"FOO": "updated", "BAZ": "qux", "NEW": "value"}
	if !reflect.DeepEqual(cfg.Env, want) {
		t.Errorf("env = %v, want %v", cfg.Env, want)
	}
}

// TestConfigUnsetEnv は `config set --unset-env` で環境変数を削除できることを確認する (issue #105)。
func TestConfigUnsetEnv(t *testing.T) {
	isolateConfigAndState(t)
	handle := "test-unset"

	// 初回 config set --env
	cmd := NewConfigCmd()
	cmd.SetArgs([]string{"set", handle, "--env", "FOO=bar", "--env", "BAZ=qux"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("config set: %v", err)
	}

	// --unset-env で削除
	cmd = NewConfigCmd()
	cmd.SetArgs([]string{"set", handle, "--unset-env", "FOO"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("config set: %v", err)
	}

	cfg, err := bridgecfg.Load(handle)
	if err != nil || cfg == nil {
		t.Fatalf("load: %v %v", cfg, err)
	}
	want := map[string]string{"BAZ": "qux"}
	if !reflect.DeepEqual(cfg.Env, want) {
		t.Errorf("env = %v, want %v", cfg.Env, want)
	}

	// 全部削除すると nil になる
	cmd = NewConfigCmd()
	cmd.SetArgs([]string{"set", handle, "--unset-env", "BAZ"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("config set: %v", err)
	}

	cfg, err = bridgecfg.Load(handle)
	if err != nil || cfg == nil {
		t.Fatalf("load: %v %v", cfg, err)
	}
	if cfg.Env != nil {
		t.Errorf("env = %v, want nil", cfg.Env)
	}
}

// TestConfigEnvValidation は env key の validation を確認する (issue #105)。
func TestConfigEnvValidation(t *testing.T) {
	isolateConfigAndState(t)
	handle := "test-validation"

	// KEY=VALUE 形式でない
	cmd := NewConfigCmd()
	cmd.SetArgs([]string{"set", handle, "--env", "NOVALUE"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "must be KEY=VALUE") {
		t.Errorf("config set --env NOVALUE: want error, got %v", err)
	}

	// KEY が不正 (数字で始まる)
	cmd = NewConfigCmd()
	cmd.SetArgs([]string{"set", handle, "--env", "123FOO=bar"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "must start with [A-Za-z_]") {
		t.Errorf("config set --env 123FOO=bar: want error, got %v", err)
	}

	// KEY が不正 (- を含む)
	cmd = NewConfigCmd()
	cmd.SetArgs([]string{"set", handle, "--env", "FOO-BAR=baz"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "contains invalid character") {
		t.Errorf("config set --env FOO-BAR=baz: want error, got %v", err)
	}

	// 正常: _ で始まる / 含む
	cmd = NewConfigCmd()
	cmd.SetArgs([]string{"set", handle, "--env", "_FOO_BAR=baz"})
	if err := cmd.Execute(); err != nil {
		t.Errorf("config set --env _FOO_BAR=baz: unexpected error %v", err)
	}
}

// TestSpawnUsesConfigEnv は spawn が config の env を追加することを確認する (issue #105)。
// 実 bridge を起動しないで、spawn のログに "note: config env added:" が出ることを確認する。
func TestSpawnUsesConfigEnv(t *testing.T) {
	t.Skip("TODO: implement integration test for config env")
	// この test は実際に bridge を起動して /proc/<pid>/environ を確認する必要があるが、
	// 単体テストでは mock を使うか、または手動テストで確認する方が良い。
	// 後で統合テストとして実装する。
}

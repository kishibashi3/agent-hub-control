package bridgecfg

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCreateIfAbsentDoesNotOverwrite: 既存 config を上書きしない (issue #106 項目 3)。
func TestCreateIfAbsentDoesNotOverwrite(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ok, err := CreateIfAbsent(&BridgeConfig{Handle: "h", Workdir: "/a"})
	if err != nil || !ok {
		t.Fatalf("first create: ok=%v err=%v", ok, err)
	}
	ok, err = CreateIfAbsent(&BridgeConfig{Handle: "h", Workdir: "/b"})
	if err != nil || ok {
		t.Fatalf("second create: ok=%v err=%v, want false/nil", ok, err)
	}
	c, _ := Load("h")
	if c.Workdir != "/a" {
		t.Errorf("workdir = %q, want /a (existing config must not change)", c.Workdir)
	}
}

// TestListHandlesIgnoresUnreadable: parse できない config があっても列挙でき、その handle は「ある」と数える (項目 1)。
func TestListHandlesIgnoresUnreadable(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if _, err := CreateIfAbsent(&BridgeConfig{Handle: "good", Workdir: "/a"}); err != nil {
		t.Fatal(err)
	}
	dir, _ := configDir()
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := ListHandles()
	if err != nil {
		t.Fatal(err)
	}
	if !m["good"] || !m["bad"] || len(m) != 2 {
		t.Errorf("handles = %v", m)
	}
}

package state

import (
	"os/exec"
	"testing"
)

func TestStoppingMarker(t *testing.T) {
	t.Setenv("AGENT_HUB_HOME", t.TempDir())
	if IsStoppingPID("h", 1) {
		t.Fatal("no marker must be false")
	}
	// 生きているが bridge でない pid (テスト自身) は stale 扱い。
	cmd := exec.Command("sleep", "5")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	if err := MarkStopping("h", cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	if IsStoppingPID("h", cmd.Process.Pid) {
		t.Error("marker pointing at a non-bridge exe (pid reuse) must be stale")
	}
	if IsStoppingPID("h", cmd.Process.Pid+1) {
		t.Error("marker for another pid must be false")
	}
	ClearStopping("h")
	ClearStopping("h") // 無くても何もしない
}

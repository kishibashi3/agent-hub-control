package state

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// stopping は `bridge stop` が止めている最中の bridge を示す一時ファイル state/<handle>.stopping
// (issue #106 項目 3)。中身は止める対象の pid。config も state の Entry の形も変えず、古い binary は
// このファイルを読まずに無視する。spawn は ready 待ちの後、config を作る前と後に見て、止められている
// 最中なら config を作らない / 作った config に stopped_at を付ける。
func stoppingPath(handle string) (string, error) {
	d, err := stateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, handle+".stopping"), nil
}

// MarkStopping は handle の bridge (pid) を止め始めた印を置く。
func MarkStopping(handle string, pid int) error {
	p, err := stoppingPath(handle)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(strconv.Itoa(pid)+"\n"), 0o600)
}

// ClearStopping は印を消す。無ければ何もしない。
func ClearStopping(handle string) {
	if p, err := stoppingPath(handle); err == nil {
		_ = os.Remove(p)
	}
}

// IsStoppingPID は pid の bridge が handle で止められている最中かを返す。印の pid が違う、または印の
// pid が死んでいる / pid が再利用されて bridge の exe でない (stop が異常終了して印が残った) ときは
// false (stale)。
func IsStoppingPID(handle string, pid int) bool {
	p, err := stoppingPath(handle)
	if err != nil {
		return false
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	marked, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || marked != pid {
		return false
	}
	// 生死と、pid 再利用の確認 (exe が bridge-* であること)。
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	exe, err := ReadExe(pid)
	if err != nil {
		return false
	}
	return LooksLikeBridgeExe(exe)
}

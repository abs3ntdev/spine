package koplugin

import (
	"os/exec"
	"testing"
)

func TestKOReaderSync(t *testing.T) {
	bin, err := exec.LookPath("luajit")
	if err != nil {
		t.Skip("install LuaJIT to run the KOReader behavior tests")
	}
	if out, err := exec.Command(bin, "sync_test.lua").CombinedOutput(); err != nil {
		t.Fatalf("LuaJIT: %v\n%s", err, out)
	}
}

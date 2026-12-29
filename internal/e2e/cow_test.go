package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// scripts/test-cow.sh runs this on filesystems that can share blocks.
func TestCopyOnWrite(t *testing.T) {
	if os.Getenv("UNDOBOX_COW") == "" {
		t.Skip("needs a copy-on-write filesystem; see scripts/test-cow.sh")
	}
	b := newBox(t)
	b.write("video.bin", blob(60<<20, 1))
	b.write("video2.bin", blob(5<<20+123, 2))
	before := fingerprint(t, b.dir)
	b.undobox("protect", "--no-background")
	objs, _ := filepath.Glob(filepath.Join(b.home, "folders", "*", "objects", "*"))
	if len(objs) != 2 || !strings.HasSuffix(objs[0], ".c") || !strings.HasSuffix(objs[1], ".c") {
		t.Fatalf("the big files were copied, not shared: %v", objs)
	}
	b.undobox("run", "--", "sh", "-c", "printf broken | dd of=video.bin conv=notrunc bs=1 seek=1000000 2>/dev/null; rm video2.bin")
	b.undobox("undo", "--yes")
	same(t, "the folder", fingerprint(t, b.dir), before)
	if out := b.undobox("check"); !strings.Contains(out, " 0 damaged") {
		t.Error(out)
	}
}

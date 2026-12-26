package watch

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDetachJoinsARunnerWithoutARecord(t *testing.T) {
	sp := filepath.Join(t.TempDir(), "s", "state.json")
	// What a runner that crashed long ago left.
	if err := os.MkdirAll(filepath.Dir(sp), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(PIDPath(sp), []byte(`{"pid":999999999,"started_at":1,"argv":["x","--state=`+sp+`"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	release, err := Claim(sp)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadRecord(sp); ok {
		t.Error("the record of a gone runner is still there")
	}
	res, err := Detach(sp, "/does/not/exist", nil)
	if err != nil || res["status"] != "running" || res["pid"] != os.Getpid() {
		t.Errorf("Detach beside a live runner = %v, %v", res, err)
	}
	var busy *BusyError
	if _, err := Claim(sp); !errors.As(err, &busy) || busy.PID != os.Getpid() {
		t.Errorf("second Claim = %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if release, err = Claim(sp); err != nil {
		t.Fatalf("Claim after release: %v", err)
	}
	_ = release()
}

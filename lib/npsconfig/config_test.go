package npsconfig

import (
	"os"
	"path/filepath"
	"testing"

	beego "github.com/beego/beego/v2/server/web"
)

func TestReloadKeepsLastValidINI(t *testing.T) {
	file := filepath.Join(t.TempDir(), "nps.conf")
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("BEEGO_RUNMODE", "dev")
	write("web_username=global\n[dev]\nweb_username=first\nallow_user_login=false\n")
	if err := Load(file); err != nil {
		t.Fatal(err)
	}
	if got := beego.AppConfig.DefaultString("web_username", ""); got != "first" {
		t.Fatal(got)
	}
	write("web_username=global\n[dev]\nweb_username=second\nallow_user_login=true\n")
	if err := Reload(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"include missing.conf\n", "LogOutputs=unknown,{}\n", "[listen]\nhttpport=invalid\n"} {
		write("web_username=broken\n" + bad)
		if err := Reload(); err == nil {
			t.Fatalf("accepted invalid reload %q", bad)
		}
		if got := beego.AppConfig.DefaultString("web_username", ""); got != "second" || !beego.AppConfig.DefaultBool("allow_user_login", false) {
			t.Fatalf("previous settings lost after %q", bad)
		}
	}
}

func TestConfigFileFallback(t *testing.T) {
	runDir, exeDir := t.TempDir(), t.TempDir()
	primary := filepath.Join(runDir, "conf", "nps.conf")
	fallback := filepath.Join(exeDir, "conf", "nps.conf")
	if got := File("", runDir, exeDir); got != fallback {
		t.Fatalf("automatic discovery: %q", got)
	}
	if got := File(runDir, runDir, exeDir); got != primary {
		t.Fatalf("explicit missing config: %q", got)
	}
	if err := os.Mkdir(filepath.Dir(primary), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(primary, []byte("LogOutputs=unknown,{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := File("", runDir, exeDir); got != primary {
		t.Fatalf("invalid config selected %q", got)
	}
}

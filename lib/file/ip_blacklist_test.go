package file

import (
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestIPBlacklistMatchesAndPreservesPreviousRulesOnError(t *testing.T) {
	var b IPBlacklist
	if err := b.Set(" 192.0.2.42/24\r\n\r\n198.51.100.7\r\n2001:db8:1::/48\r\n::ffff:203.0.113.0/120\r\n"); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		ip   string
		want bool
	}{
		{"192.0.2.10", true},
		{"192.0.3.10", false},
		{"198.51.100.7", true},
		{"198.51.100.8", false},
		{"::ffff:192.0.2.10", true},
		{"203.0.113.2", true},
		{"2001:db8:1::abcd", true},
		{"2001:db8:2::abcd", false},
	} {
		if got := b.Contains(netip.MustParseAddr(test.ip)); got != test.want {
			t.Errorf("contains %s = %t, want %t", test.ip, got, test.want)
		}
	}
	if err := b.Set("\n192.0.3.0/24\ninvalid"); err == nil || !strings.Contains(err.Error(), "line 3") {
		t.Fatalf("invalid edit error = %v, want line 3", err)
	}
	if !b.Contains(netip.MustParseAddr("192.0.2.10")) || b.Contains(netip.MustParseAddr("192.0.3.10")) {
		t.Fatal("invalid edit changed active rules")
	}
	if err := b.Set(""); err != nil || b.Contains(netip.MustParseAddr("192.0.2.10")) {
		t.Fatalf("clearing rules, error = %v", err)
	}
}

func TestIPBlacklistLegacyClientsAndConcurrentSnapshots(t *testing.T) {
	var c Client
	err := json.Unmarshal([]byte(`{"Id":7,"BlackIpList":["192.0.2.0/24\ninvalid","2001:db8::/32"]}`), &c)
	if err != nil {
		t.Fatal(err)
	}
	if !c.BlackIpList.Contains(netip.MustParseAddr("192.0.2.10")) ||
		!c.BlackIpList.Contains(netip.MustParseAddr("2001:db8::1")) {
		t.Fatal("valid rules from the legacy client were not applied")
	}
	if err := c.BlackIpList.validationError(); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("legacy invalid rule error = %v", err)
	}
	if got := c.BlackIpList.Text("\n"); !strings.Contains(got, "\ninvalid\n") {
		t.Fatalf("legacy rules unavailable for editing: %q", got)
	}
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for range 100 {
				if !c.BlackIpList.Contains(netip.MustParseAddr("192.0.2.10")) {
					t.Error("reader saw a partial blacklist")
				}
				if _, err := json.Marshal(&c); err != nil {
					t.Error(err)
				}
			}
		})
	}
	for range 100 {
		for _, rules := range []string{"192.0.2.0/24", "192.0.2.10\n2001:db8::/32"} {
			if err := c.BlackIpList.Set(rules); err != nil {
				t.Error(err)
			}
		}
	}
	readers.Wait()
}

func TestSaveGlobalIPBlacklistPublishesOnlySavedRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "global.json")
	db := &DbUtils{JsonDb: &JsonDb{GlobalFilePath: path}}
	if err := db.SaveGlobal("192.0.2.0/24\n2001:db8::/32"); err != nil {
		t.Fatal(err)
	}
	loaded := &DbUtils{JsonDb: &JsonDb{GlobalFilePath: path}}
	loaded.JsonDb.LoadGlobalFromJsonFile()
	if global := loaded.GetGlobal(); global == nil ||
		!global.BlackIpList.Contains(netip.MustParseAddr("192.0.2.10")) ||
		!global.BlackIpList.Contains(netip.MustParseAddr("2001:db8::1")) {
		t.Fatal("saved global rules did not survive reload")
	}

	previous := db.GetGlobal()
	if err := db.SaveGlobal("\ninvalid"); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("invalid global rule error = %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveGlobal("192.0.3.0/24"); err == nil {
		t.Fatal("expected error replacing a directory")
	}
	if db.GetGlobal() != previous {
		t.Fatal("unsaved global rules were published")
	}
}

package config

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testKeyHex = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

func setEnv(t *testing.T, key, value string) {
	t.Helper()
	t.Setenv(key, value)
}

func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"OUTPOST_STORAGE_ADDR", "OUTPOST_STORAGE_DB", "OUTPOST_STORAGE_HMAC_KEY",
		"OUTPOST_STORAGE_ORIGINS", "OUTPOST_STORAGE_RATE", "OUTPOST_STORAGE_ENV_FILE",
		"OUTPOST_STORAGE_LOG_LEVEL",
	} {
		setEnv(t, k, "")
	}
}

// The HMAC key is the one setting with no safe default: a service that invents
// one on each boot silently orphans every record it has written.
func TestLoadRefusesWithoutHMACKey(t *testing.T) {
	clearEnv(t)
	if _, err := Load(Flags{}); err != ErrMissingHMACKey {
		t.Fatalf("want ErrMissingHMACKey, got %v", err)
	}
}

func TestLoadRejectsShortKey(t *testing.T) {
	clearEnv(t)
	setEnv(t, "OUTPOST_STORAGE_HMAC_KEY", "00112233")
	if _, err := Load(Flags{}); err == nil {
		t.Fatal("want error for a short key, got nil")
	}
}

func TestLoadRejectsNonHexKey(t *testing.T) {
	clearEnv(t)
	setEnv(t, "OUTPOST_STORAGE_HMAC_KEY", strings.Repeat("zz", 32))
	if _, err := Load(Flags{}); err == nil {
		t.Fatal("want error for a non-hex key, got nil")
	}
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)
	setEnv(t, "OUTPOST_STORAGE_HMAC_KEY", testKeyHex)

	cfg, err := Load(Flags{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != DefaultAddr {
		t.Errorf("Addr = %q, want %q", cfg.Addr, DefaultAddr)
	}
	if cfg.DBPath != DefaultDBPath {
		t.Errorf("DBPath = %q, want %q", cfg.DBPath, DefaultDBPath)
	}
	if len(cfg.HMACKey) != 32 {
		t.Errorf("HMACKey length = %d, want 32", len(cfg.HMACKey))
	}
	wantOrigins := []string{"https://wishlist.lmorchard.com"}
	if len(cfg.Origins) != len(wantOrigins) || cfg.Origins[0] != wantOrigins[0] {
		t.Errorf("Origins = %v, want %v", cfg.Origins, wantOrigins)
	}
}

// Precedence is the whole point of this package, so each tier gets a case.
func TestPrecedenceFlagsBeatEnvBeatFile(t *testing.T) {
	clearEnv(t)

	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	body := "OUTPOST_STORAGE_ADDR=from-file\n" +
		"OUTPOST_STORAGE_DB=from-file-db\n" +
		"OUTPOST_STORAGE_HMAC_KEY=" + testKeyHex + "\n"
	if err := os.WriteFile(envPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	// File only.
	cfg, err := Load(Flags{EnvFile: envPath})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "from-file" {
		t.Errorf("addr from file = %q", cfg.Addr)
	}

	// Env beats file.
	setEnv(t, "OUTPOST_STORAGE_ADDR", "from-env")
	cfg, err = Load(Flags{EnvFile: envPath})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "from-env" {
		t.Errorf("addr from env = %q", cfg.Addr)
	}

	// Flag beats env.
	cfg, err = Load(Flags{EnvFile: envPath, Addr: "from-flag"})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "from-flag" {
		t.Errorf("addr from flag = %q", cfg.Addr)
	}
}

func TestLoadOriginsSplits(t *testing.T) {
	clearEnv(t)
	setEnv(t, "OUTPOST_STORAGE_HMAC_KEY", testKeyHex)
	setEnv(t, "OUTPOST_STORAGE_ORIGINS", "https://a.example, https://b.example ,")

	cfg, err := Load(Flags{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Origins) != 2 || cfg.Origins[0] != "https://a.example" || cfg.Origins[1] != "https://b.example" {
		t.Fatalf("Origins = %v", cfg.Origins)
	}
}

func TestValidateRejectsEmptyPaths(t *testing.T) {
	if err := (&Config{Addr: ""}).Validate(); err == nil {
		t.Error("want error for empty addr")
	}
	if err := (&Config{Addr: ":8080", DBPath: ""}).Validate(); err == nil {
		t.Error("want error for empty db path")
	}
	if err := (&Config{Addr: ":8080", DBPath: "/data/x.db"}).Validate(); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestParseRate(t *testing.T) {
	cases := []struct {
		in      string
		count   int
		window  int
		wantErr bool
	}{
		{"10/min", 10, 60, false},
		{"5/s", 5, 1, false},
		{"100/hour", 100, 3600, false},
		{"10", 0, 0, true},
		{"x/min", 0, 0, true},
		{"10/fortnight", 0, 0, true},
	}
	for _, c := range cases {
		count, window, err := ParseRate(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("ParseRate(%q): want error", c.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseRate(%q): %v", c.in, err)
			continue
		}
		if count != c.count || window != c.window {
			t.Errorf("ParseRate(%q) = %d/%d, want %d/%d", c.in, count, window, c.count, c.window)
		}
	}
}

func TestKeyDecodesToExpectedBytes(t *testing.T) {
	clearEnv(t)
	setEnv(t, "OUTPOST_STORAGE_HMAC_KEY", testKeyHex)
	cfg, err := Load(Flags{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want, _ := hex.DecodeString(testKeyHex)
	if string(cfg.HMACKey) != string(want) {
		t.Error("decoded key does not match the hex input")
	}
}

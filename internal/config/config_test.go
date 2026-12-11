package config

import (
	"strings"
	"testing"
)

const testAPIToken = "0123456789abcdef0123456789abcdef0123456789abcdef"

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestProductionFailFastRejectsMissingAndDefaultSecrets(t *testing.T) {
	cases := []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{
			name: "missing api token",
			env:  map[string]string{"SMARTHOME_ENV": "production", "SMARTHOME_SIG_KEY": "real-unique-key-99", "SMARTHOME_PIN": "849201"},
			want: "SMARTHOME_API_TOKEN",
		},
		{
			name: "placeholder sig key rejected in production",
			env:  map[string]string{"SMARTHOME_ENV": "production", "SMARTHOME_API_TOKEN": testAPIToken, "SMARTHOME_SIG_KEY": "CHANGE_ME_RC522_SECRET", "SMARTHOME_PIN": "849201"},
			want: "SMARTHOME_SIG_KEY",
		},
		{
			name: "default PIN 1234 rejected in production",
			env:  map[string]string{"SMARTHOME_ENV": "production", "SMARTHOME_API_TOKEN": testAPIToken, "SMARTHOME_SIG_KEY": "real-unique-key-99", "SMARTHOME_PIN": "1234"},
			want: "SMARTHOME_PIN",
		},
		{
			name: "missing PIN rejected in production",
			env:  map[string]string{"SMARTHOME_ENV": "production", "SMARTHOME_API_TOKEN": testAPIToken, "SMARTHOME_SIG_KEY": "real-unique-key-99"},
			want: "SMARTHOME_PIN",
		},
		{
			name: "sim forbidden in production",
			args: []string{"-sim"},
			env:  map[string]string{"SMARTHOME_ENV": "production", "SMARTHOME_API_TOKEN": testAPIToken, "SMARTHOME_SIG_KEY": "real-unique-key-99", "SMARTHOME_PIN": "849201"},
			want: "simulator",
		},
		{
			name: "sig none forbidden in production",
			args: []string{"-sig", "none"},
			env:  map[string]string{"SMARTHOME_ENV": "production", "SMARTHOME_API_TOKEN": testAPIToken, "SMARTHOME_SIG_KEY": "real-unique-key-99", "SMARTHOME_PIN": "849201"},
			want: "none",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(tc.args, envMap(tc.env))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestProductionValidConfigSucceedsAndRedactsSecrets(t *testing.T) {
	sigKey := "prod-arduino-key-8492a7"
	pin := "748291"
	cfg, err := Load(nil, envMap(map[string]string{
		"SMARTHOME_ENV":       "production",
		"SMARTHOME_API_TOKEN": testAPIToken,
		"SMARTHOME_SIG_KEY":   sigKey,
		"SMARTHOME_PIN":       pin,
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.GasAlarmBelow != 100 || cfg.TempAlarmAbove != 40 {
		t.Fatalf("hardware thresholds altered: gas=%d temp=%v", cfg.GasAlarmBelow, cfg.TempAlarmAbove)
	}
	summary := cfg.String()
	for _, secret := range []string{testAPIToken, sigKey, pin} {
		if strings.Contains(summary, secret) {
			t.Fatalf("secret leaked in config summary: %s", summary)
		}
	}
	if !strings.Contains(summary, "api_token=[REDACTED]") || !strings.Contains(summary, "sig_key=[REDACTED]") || !strings.Contains(summary, "pin=[REDACTED]") {
		t.Fatalf("unexpected summary format: %s", summary)
	}
}

// The Pi's screen listens on 127.0.0.1 and the phone on the LAN or VPN
// address: one hub, several addresses.
func TestSeveralListenAddresses(t *testing.T) {
	env := envMap(map[string]string{"SMARTHOME_API_TOKEN": testAPIToken, "SMARTHOME_ADDR": "127.0.0.1:8080, 192.168.0.103:8080"})
	cfg, err := Load([]string{"-sim"}, env)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Addrs(); len(got) != 2 || got[0] != "127.0.0.1:8080" || got[1] != "192.168.0.103:8080" {
		t.Fatalf("addresses %q", got)
	}
	for _, bad := range []string{"127.0.0.1", "127.0.0.1:8080,lan", " , "} {
		if _, err := Load([]string{"-sim", "-addr", bad}, env); err == nil {
			t.Fatalf("address %q accepted", bad)
		}
	}
}

func TestHomeName(t *testing.T) {
	env := envMap(map[string]string{"SMARTHOME_API_TOKEN": testAPIToken, "SMARTHOME_HOME_NAME": "Apartament 12"})
	cfg, err := Load([]string{"-sim"}, env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HomeName != "Apartament 12" {
		t.Fatalf("home name %q", cfg.HomeName)
	}
	for _, bad := range []string{"", " Casa", strings.Repeat("x", 41), "Casa\n1"} {
		if _, err := Load([]string{"-sim", "-home-name", bad}, env); err == nil {
			t.Fatalf("home name %q accepted", bad)
		}
	}
}

func TestEncryptedOnly(t *testing.T) {
	base := map[string]string{"SMARTHOME_API_TOKEN": testAPIToken}
	cfg, err := Load([]string{"-sim"}, envMap(base))
	if err != nil || cfg.EncryptedOnly {
		t.Fatalf("default: %v %v", cfg.EncryptedOnly, err)
	}
	base["SMARTHOME_ENCRYPTED_ONLY"] = "true"
	if cfg, err = Load([]string{"-sim"}, envMap(base)); err != nil || !cfg.EncryptedOnly {
		t.Fatalf("from the env: %v %v", cfg.EncryptedOnly, err)
	}
	if !strings.Contains(cfg.RedactedSummary(), "encrypted_only=true") {
		t.Fatalf("summary %q", cfg.RedactedSummary())
	}
	if cfg, err = Load([]string{"-sim", "-encrypted-only=false"}, envMap(base)); err != nil || cfg.EncryptedOnly {
		t.Fatalf("the flag wins: %v %v", cfg.EncryptedOnly, err)
	}
	base["SMARTHOME_ENCRYPTED_ONLY"] = "da"
	if _, err := Load([]string{"-sim"}, envMap(base)); err == nil {
		t.Fatal("a value that is not true or false was accepted")
	}
}

func TestDownloadsCanBeTurnedOff(t *testing.T) {
	for name, get := range map[string]func(Config) bool{
		"SMARTHOME_ENERGY_PRICES": func(c Config) bool { return c.EnergyPrices },
		"SMARTHOME_WEATHER":       func(c Config) bool { return c.Weather },
	} {
		base := map[string]string{"SMARTHOME_API_TOKEN": testAPIToken}
		if cfg, err := Load([]string{"-sim"}, envMap(base)); err != nil || !get(cfg) {
			t.Fatalf("%s, default: %v %v", name, get(cfg), err)
		}
		base[name] = "false"
		if cfg, err := Load([]string{"-sim"}, envMap(base)); err != nil || get(cfg) {
			t.Fatalf("%s from the env: %v %v", name, get(cfg), err)
		}
		base[name] = "nu"
		if _, err := Load([]string{"-sim"}, envMap(base)); err == nil {
			t.Fatalf("%s: a value that is not true or false was accepted", name)
		}
	}
}

func TestAlarmLED(t *testing.T) {
	env := func(gpio string) func(string) string {
		return envMap(map[string]string{"SMARTHOME_API_TOKEN": testAPIToken, "SMARTHOME_ALARM_LED_GPIO": gpio})
	}
	for gpio, want := range map[string]int{"": 0, "0": 0, "17": 17} {
		if cfg, err := Load([]string{"-sim"}, env(gpio)); err != nil || cfg.AlarmLED != want {
			t.Fatalf("%q: %d %v", gpio, cfg.AlarmLED, err)
		}
	}
	for _, gpio := range []string{"1", "28", "-1", "GPIO17"} {
		if _, err := Load([]string{"-sim"}, env(gpio)); err == nil {
			t.Fatalf("%q was accepted", gpio)
		}
	}
}

func TestKioskBootstrapSettings(t *testing.T) {
	env := envMap(map[string]string{"SMARTHOME_API_TOKEN": testAPIToken})
	cfg, err := Load([]string{"-sim", "-kiosk-bootstrap", "/run/smarthome/kiosk.bootstrap", "-kiosk-group", "smarthome-kiosk"}, env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.KioskBootstrap != "/run/smarthome/kiosk.bootstrap" || cfg.KioskGroup != "smarthome-kiosk" {
		t.Fatalf("kiosk settings %q %q", cfg.KioskBootstrap, cfg.KioskGroup)
	}
	if _, err := Load([]string{"-sim", "-kiosk-bootstrap", "kiosk.bootstrap"}, env); err == nil {
		t.Fatal("relative secret path accepted")
	}
	if _, err := Load([]string{"-sim", "-kiosk-group", "smarthome-kiosk"}, env); err == nil {
		t.Fatal("kiosk group without a secret file accepted")
	}
}

func TestDevSimGeneratesEphemeralSigKeyWithoutHardcoding(t *testing.T) {
	cfg, err := Load([]string{"-sim"}, envMap(map[string]string{
		"SMARTHOME_ENV":       "development",
		"SMARTHOME_API_TOKEN": testAPIToken,
	}))
	if err != nil {
		t.Fatalf("dev -sim failed: %v", err)
	}
	if cfg.SigKey == "" || cfg.SigKey == "CHANGE_ME_RC522_SECRET" {
		t.Fatalf("unexpected ephemeral sig key state")
	}
	if cfg.PIN != "" {
		t.Fatalf("PIN must remain empty (never default 1234), got len %d", len(cfg.PIN))
	}
}

func TestDevRealHardwareRequiresSigKey(t *testing.T) {
	_, err := Load(nil, envMap(map[string]string{
		"SMARTHOME_ENV":       "development",
		"SMARTHOME_API_TOKEN": testAPIToken,
	}))
	if err == nil || !strings.Contains(err.Error(), "SMARTHOME_SIG_KEY") {
		t.Fatalf("expected SMARTHOME_SIG_KEY error for non-sim mode, got %v", err)
	}
}

func TestBuildingMode(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	cfg, err := Load([]string{"-mode=building"}, env(map[string]string{"SMARTHOME_PIN": "849201", "SMARTHOME_SCREEN_ADDR": ":8090", "SMARTHOME_ADDR": ":8091"}))
	if err != nil {
		t.Fatalf("a building needs no token, Arduino key or camera: %v", err)
	}
	if cfg.Mode != ModeBuilding || cfg.ScreenAddr != ":8090" || !strings.Contains(cfg.RedactedSummary(), "mode=building") {
		t.Fatalf("%+v", cfg)
	}
	if _, err := Load([]string{"-mode=building"}, env(map[string]string{})); err == nil {
		t.Fatal("a building without a PIN")
	}
	if _, err := Load([]string{"-mode=building"}, env(map[string]string{"SMARTHOME_PIN": "123456"})); err == nil {
		t.Fatal("a building with a known default PIN")
	}
	if _, err := Load([]string{"-mode=tower"}, env(map[string]string{"SMARTHOME_PIN": "849201"})); err == nil {
		t.Fatal("an unknown mode")
	}
	if _, err := Load([]string{"-screen-addr=:8090", "-sim"}, env(map[string]string{"SMARTHOME_API_TOKEN": strings.Repeat("a", 32)})); err == nil {
		t.Fatal("a screen address on a home's hub")
	}
}

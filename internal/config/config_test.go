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

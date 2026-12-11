package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	EnvDevelopment = "development"
	EnvTest        = "test"
	EnvProduction  = "production"
)

// Known insecure placeholder/default values that must never be accepted in production.
var insecureSigKeys = map[string]bool{
	"change_me_rc522_secret": true,
	"change_me":              true,
	"secret":                 true,
	"test-secret":            true,
	"default":                true,
}

var insecurePINs = map[string]bool{
	"1234":   true,
	"0000":   true,
	"1111":   true,
	"123456": true,
	"9999":   true,
}

// Config holds all runtime settings for the SmartHome Go backend.
// Secret fields (SigKey, PIN, APIToken) are read exclusively from environment
// variables and are never serialized into RedactedSummary / String output.
type Config struct {
	Env        string
	Addr       string
	SerialPort string
	Baud       int
	Sim        bool
	DataDir    string

	SigMode string
	SigKey  string

	PIN      string
	APIToken string

	UnlockMs       int
	ExitDelay      time.Duration
	GasAlarmBelow  int
	TempAlarmAbove float64
	RFIDAuthority  string

	CameraEnabled   bool
	CamWidth        int
	CamHeight       int
	CamFPS          int
	MotionThreshold float64

	PersonModel     string
	PersonThreshold float64
	AIThreads       int

	MaxSSEClients int
	MaxMJPEG      int

	// EnergyPrices lets the hub download the hourly electricity prices and
	// the day's exchange rate (internal/energy/prices.go). Nothing about the
	// home is sent; off, the prices are simulated.
	EnergyPrices bool

	// Weather lets the hub download the forecast of the dashboard's top bar
	// (internal/weather). It sends the city's coordinates, nothing else.
	Weather bool

	// AlarmLED is the GPIO of the Pi that blinks a lamp during an emergency
	// (internal/alarmled); 0 = none.
	AlarmLED int

	// KioskBootstrap is the file that holds the one-time secret the Pi's own
	// screen signs in with ("" = it signs in with the API token, like any
	// browser). KioskGroup may read that file: the screen's desktop user.
	KioskBootstrap string
	KioskGroup     string

	// HomeName tells this home apart from others: the phone app shows it for
	// each hub it pairs with (one hub per home, many homes in a complex).
	HomeName string
	// EncryptedOnly closes the API to the network except for the encrypted
	// channel: phones must pair with their own key (docs/API_CONTRACT.md §2.3).
	EncryptedOnly bool

	// Mode is "home" (a home's hub, the default) or "building": a building's
	// alarm hub, which apartments link to (docs/BUILDING.md). HomeName is
	// then the building's name.
	Mode string
	// ScreenAddr is an extra listen address for the building's screen only:
	// what arrives there counts as from this computer. In a container, where
	// the screen port is published on the computer's 127.0.0.1 alone.
	ScreenAddr string
	// BuildingURL is the address apartments reach a building on, shown with
	// each link code (a container cannot know it).
	BuildingURL string
}

const (
	ModeHome     = "home"
	ModeBuilding = "building"
)

// Addrs lists the addresses to listen on: Addr holds one, or several
// separated by commas (the Pi's screen on 127.0.0.1, the phone on the LAN or
// VPN address).
func (c Config) Addrs() []string {
	var out []string
	for _, a := range strings.Split(c.Addr, ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// Defaults returns safe non-secret defaults matching hardware thresholds.
// No default PIN, API token, or signature secret is populated.
func Defaults() Config {
	return Config{
		Env:             EnvDevelopment,
		Mode:            ModeHome,
		Addr:            "127.0.0.1:8080",
		SerialPort:      "auto",
		Baud:            115200,
		Sim:             false,
		DataDir:         "data",
		SigMode:         "fnv16",
		UnlockMs:        5000,
		ExitDelay:       15 * time.Second,
		GasAlarmBelow:   100, // MQ sensor inverted: alarm below 100
		TempAlarmAbove:  40,  // Fire alarm at >= 40°C
		RFIDAuthority:   "pi",
		CameraEnabled:   true,
		HomeName:        "Smart Home",
		CamWidth:        640,
		CamHeight:       480,
		CamFPS:          10,
		MotionThreshold: 0.03,
		PersonModel:     "ai/yolox_nano.onnx",
		PersonThreshold: 0.5,
		AIThreads:       2,
		MaxSSEClients:   20,
		MaxMJPEG:        4,
		EnergyPrices:    true,
		Weather:         true,
	}
}

// Load parses command-line flags and environment variables using getenv,
// applies environment-specific defaults, and validates the resulting config.
// Secrets are read exclusively from environment variables (never CLI flags).
func Load(args []string, getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	cfg := Defaults()
	if v := strings.TrimSpace(getenv("SMARTHOME_ENV")); v != "" {
		cfg.Env = strings.ToLower(v)
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_ADDR")); v != "" {
		cfg.Addr = v
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_SERIAL")); v != "" {
		cfg.SerialPort = v
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_DATA_DIR")); v != "" {
		cfg.DataDir = v
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_SIG_MODE")); v != "" {
		cfg.SigMode = strings.ToLower(v)
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_PERSON_MODEL")); v != "" {
		cfg.PersonModel = v
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_KIOSK_BOOTSTRAP")); v != "" {
		cfg.KioskBootstrap = v
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_KIOSK_GROUP")); v != "" {
		cfg.KioskGroup = v
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_HOME_NAME")); v != "" {
		cfg.HomeName = v
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_MODE")); v != "" {
		cfg.Mode = strings.ToLower(v)
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_SCREEN_ADDR")); v != "" {
		cfg.ScreenAddr = v
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_BUILDING_URL")); v != "" {
		cfg.BuildingURL = v
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_ENCRYPTED_ONLY")); v != "" {
		on, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("SMARTHOME_ENCRYPTED_ONLY must be true or false, got %q", v)
		}
		cfg.EncryptedOnly = on
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_ENERGY_PRICES")); v != "" {
		on, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("SMARTHOME_ENERGY_PRICES must be true or false, got %q", v)
		}
		cfg.EnergyPrices = on
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_WEATHER")); v != "" {
		on, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("SMARTHOME_WEATHER must be true or false, got %q", v)
		}
		cfg.Weather = on
	}
	if v := strings.TrimSpace(getenv("SMARTHOME_ALARM_LED_GPIO")); v != "" {
		gpio, err := strconv.Atoi(v)
		if err != nil {
			return Config{}, fmt.Errorf("SMARTHOME_ALARM_LED_GPIO must be a GPIO number, got %q", v)
		}
		cfg.AlarmLED = gpio
	}

	fs := flag.NewFlagSet("smarthome", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&cfg.Env, "env", cfg.Env, "runtime environment: development, test, production")
	fs.StringVar(&cfg.Addr, "addr", cfg.Addr, "HTTP listen address, or several separated by commas (default 127.0.0.1:8080)")
	fs.StringVar(&cfg.SerialPort, "serial", cfg.SerialPort, `Arduino serial port, or "auto"`)
	fs.IntVar(&cfg.Baud, "baud", cfg.Baud, "serial baud rate")
	fs.BoolVar(&cfg.Sim, "sim", cfg.Sim, "simulate the Arduino (non-production only)")
	fs.StringVar(&cfg.DataDir, "data", cfg.DataDir, "directory for runtime state, event log and snapshots")
	fs.StringVar(&cfg.SigMode, "sig", cfg.SigMode, "telemetry signature mode: fnv16, hmac, hmac-sha256, or none (dev/test only)")
	fs.IntVar(&cfg.UnlockMs, "unlock-ms", cfg.UnlockMs, "how long UNLOCK keeps the door open")
	fs.DurationVar(&cfg.ExitDelay, "exit-delay", cfg.ExitDelay, "time to leave after arming AWAY mode")
	fs.IntVar(&cfg.GasAlarmBelow, "gas-alarm-below", cfg.GasAlarmBelow, "raw gas reading below which gas alarm triggers (0 = trigger only)")
	fs.Float64Var(&cfg.TempAlarmAbove, "temp-alarm-above", cfg.TempAlarmAbove, "fire alarm temperature threshold in °C (0 = off)")
	fs.StringVar(&cfg.RFIDAuthority, "rfid-authority", cfg.RFIDAuthority, `"pi" or "arduino"`)
	fs.BoolVar(&cfg.CameraEnabled, "camera", cfg.CameraEnabled, "enable the Pi camera")
	fs.IntVar(&cfg.CamWidth, "cam-width", cfg.CamWidth, "camera width")
	fs.IntVar(&cfg.CamHeight, "cam-height", cfg.CamHeight, "camera height")
	fs.IntVar(&cfg.CamFPS, "cam-fps", cfg.CamFPS, "camera frame rate")
	fs.Float64Var(&cfg.MotionThreshold, "motion-threshold", cfg.MotionThreshold, "fraction of grid cells changed to count as motion")
	fs.StringVar(&cfg.PersonModel, "person-model", cfg.PersonModel, `path to YOLOX ONNX model ("" = off)`)
	fs.Float64Var(&cfg.PersonThreshold, "person-threshold", cfg.PersonThreshold, "AI confidence threshold (0-1)")
	fs.IntVar(&cfg.AIThreads, "ai-threads", cfg.AIThreads, "CPU cores AI detection may use")
	fs.IntVar(&cfg.MaxSSEClients, "max-sse", cfg.MaxSSEClients, "maximum simultaneous SSE connections")
	fs.IntVar(&cfg.MaxMJPEG, "max-mjpeg", cfg.MaxMJPEG, "maximum simultaneous MJPEG camera streams")
	fs.BoolVar(&cfg.EnergyPrices, "energy-prices", cfg.EnergyPrices, "download the hourly electricity prices (off = simulated prices)")
	fs.BoolVar(&cfg.Weather, "weather", cfg.Weather, "download the weather forecast (off = none in the top bar)")
	fs.IntVar(&cfg.AlarmLED, "alarm-led", cfg.AlarmLED, "GPIO of the Pi that blinks a lamp during an emergency (0 = none)")
	fs.StringVar(&cfg.KioskBootstrap, "kiosk-bootstrap", cfg.KioskBootstrap, `file for the one-time secret the Pi's screen signs in with ("" = off)`)
	fs.StringVar(&cfg.KioskGroup, "kiosk-group", cfg.KioskGroup, "group that may read the kiosk secret (the screen's desktop user)")
	fs.StringVar(&cfg.HomeName, "home-name", cfg.HomeName, "name of this home, shown on the phones paired with it")
	fs.BoolVar(&cfg.EncryptedOnly, "encrypted-only", cfg.EncryptedOnly, "from the network, answer phones only over the encrypted channel")
	fs.StringVar(&cfg.Mode, "mode", cfg.Mode, `"home" (a home's hub) or "building" (a building's alarm hub)`)
	fs.StringVar(&cfg.ScreenAddr, "screen-addr", cfg.ScreenAddr, "building mode: a listen address for the building's screen only")
	fs.StringVar(&cfg.BuildingURL, "building-url", cfg.BuildingURL, "building mode: the address apartments reach it on")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}

	cfg.Env = strings.ToLower(strings.TrimSpace(cfg.Env))
	cfg.Mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
	cfg.SigMode = strings.ToLower(strings.TrimSpace(cfg.SigMode))
	cfg.RFIDAuthority = strings.ToLower(strings.TrimSpace(cfg.RFIDAuthority))

	// Secrets come strictly from environment variables.
	cfg.SigKey = strings.TrimSpace(getenv("SMARTHOME_SIG_KEY"))
	cfg.PIN = strings.TrimSpace(getenv("SMARTHOME_PIN"))
	cfg.APIToken = strings.TrimSpace(getenv("SMARTHOME_API_TOKEN"))

	// In non-production simulator mode, generate an ephemeral per-process
	// signature key in memory if SMARTHOME_SIG_KEY was not supplied, avoiding
	// any hardcoded secret while letting local simulator runs work safely.
	if cfg.Sim && cfg.Env != EnvProduction && cfg.SigMode != "none" && cfg.SigKey == "" {
		k, err := randomHex(16)
		if err != nil {
			return Config{}, fmt.Errorf("generate ephemeral simulator signature key: %w", err)
		}
		cfg.SigKey = k
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate enforces fail-fast configuration checks.
func (c Config) Validate() error {
	switch c.Env {
	case EnvDevelopment, EnvTest, EnvProduction:
	default:
		return fmt.Errorf("invalid SMARTHOME_ENV %q (must be development, test, or production)", c.Env)
	}
	if c.Mode != ModeHome && c.Mode != ModeBuilding {
		return fmt.Errorf("invalid mode %q (home or building)", c.Mode)
	}
	if len(c.Addrs()) == 0 {
		return errors.New("addr must not be empty")
	}
	if c.ScreenAddr != "" {
		if c.Mode != ModeBuilding {
			return errors.New("screen-addr is for building mode only")
		}
		if _, port, err := net.SplitHostPort(c.ScreenAddr); err != nil || port == "" {
			return fmt.Errorf("invalid screen address %q (host:port)", c.ScreenAddr)
		}
	}
	for _, a := range c.Addrs() {
		if _, port, err := net.SplitHostPort(a); err != nil || port == "" {
			return fmt.Errorf("invalid listen address %q (host:port)", a)
		}
	}
	if c.KioskBootstrap != "" && !filepath.IsAbs(c.KioskBootstrap) {
		return fmt.Errorf("kiosk-bootstrap must be an absolute path, got %q", c.KioskBootstrap)
	}
	// GPIO0 and 1 are the header's ID pins, GPIO28 and up are not on it.
	if c.AlarmLED != 0 && (c.AlarmLED < 2 || c.AlarmLED > 27) {
		return fmt.Errorf("alarm-led must be a GPIO from 2 to 27, or 0 for none, got %d", c.AlarmLED)
	}
	if c.KioskGroup != "" && c.KioskBootstrap == "" {
		return errors.New("kiosk-group needs kiosk-bootstrap")
	}
	if n := utf8.RuneCountInString(c.HomeName); strings.TrimSpace(c.HomeName) != c.HomeName || n == 0 || n > 40 ||
		strings.ContainsFunc(c.HomeName, unicode.IsControl) {
		return fmt.Errorf("home name must be 1 to 40 characters, got %q", c.HomeName)
	}
	if c.Baud <= 0 {
		return fmt.Errorf("invalid baud rate %d", c.Baud)
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return errors.New("data directory must not be empty")
	}
	if c.Mode == ModeBuilding {
		// A building has no Arduino, camera or token: its screen opens with
		// the PIN, its apartments with their own keys.
		if c.PIN == "" || len(c.PIN) < 6 || insecurePINs[c.PIN] {
			return errors.New("a building needs SMARTHOME_PIN: at least 6 characters, not a known default")
		}
		return nil
	}
	switch c.SigMode {
	case "fnv16", "hmac", "hmac-sha256", "none":
	default:
		return fmt.Errorf("invalid sig mode %q (fnv16, hmac, hmac-sha256, none)", c.SigMode)
	}
	if c.RFIDAuthority != "pi" && c.RFIDAuthority != "arduino" {
		return fmt.Errorf("invalid rfid-authority %q (pi or arduino)", c.RFIDAuthority)
	}
	if c.UnlockMs < 1000 || c.UnlockMs > 15000 {
		return fmt.Errorf("unlock-ms must be 1000-15000, got %d", c.UnlockMs)
	}
	if c.ExitDelay < 0 {
		return errors.New("exit-delay must not be negative")
	}
	if c.GasAlarmBelow < 0 || c.GasAlarmBelow > 4095 {
		return fmt.Errorf("gas-alarm-below must be 0-4095, got %d", c.GasAlarmBelow)
	}
	if c.TempAlarmAbove < 0 || c.TempAlarmAbove > 85 {
		return fmt.Errorf("temp-alarm-above must be 0-85, got %v", c.TempAlarmAbove)
	}
	if c.MaxSSEClients < 1 {
		return errors.New("max-sse must be >= 1")
	}
	if c.MaxMJPEG < 1 {
		return errors.New("max-mjpeg must be >= 1")
	}
	if c.SigMode != "none" && c.SigKey == "" {
		return errors.New("SMARTHOME_SIG_KEY is required when signature mode is not none")
	}
	if (c.SigMode == "hmac" || c.SigMode == "hmac-sha256") && len(c.SigKey) < 8 {
		return errors.New("SMARTHOME_SIG_KEY must be at least 8 characters for hmac modes")
	}
	if len(c.APIToken) < 32 {
		return errors.New("SMARTHOME_API_TOKEN is required and must be at least 32 characters (no default token)")
	}

	if c.Env == EnvProduction {
		if c.Sim {
			return errors.New("simulator (-sim) cannot be enabled in production")
		}
		if c.SigMode == "none" {
			return errors.New("sig mode 'none' is forbidden in production")
		}
		if insecureSigKeys[strings.ToLower(c.SigKey)] || len(c.SigKey) < 12 {
			return errors.New("SMARTHOME_SIG_KEY is weak or uses a known placeholder; set a unique secret (>=12 chars) for production")
		}
		if c.PIN == "" || len(c.PIN) < 6 || insecurePINs[c.PIN] {
			return errors.New("SMARTHOME_PIN is required in production, must be >= 6 characters, and must not use a known default PIN")
		}
	}
	return nil
}

// RedactedSummary returns a log-safe summary containing zero secret values.
func (c Config) RedactedSummary() string {
	return fmt.Sprintf(
		"mode=%s env=%s addr=%s screen_addr=%q building_url=%q sim=%t serial=%s baud=%d sig_mode=%s sig_key=%s pin=%s api_token=%s gas_alarm_below=%d temp_alarm_above=%.1f camera=%t max_sse=%d max_mjpeg=%d kiosk_bootstrap=%q home=%q encrypted_only=%t energy_prices=%t weather=%t alarm_led=%d",
		c.Mode, c.Env, c.Addr, c.ScreenAddr, c.BuildingURL, c.Sim, c.SerialPort, c.Baud, c.SigMode,
		secretState(c.SigKey), secretState(c.PIN), secretState(c.APIToken),
		c.GasAlarmBelow, c.TempAlarmAbove, c.CameraEnabled, c.MaxSSEClients, c.MaxMJPEG, c.KioskBootstrap, c.HomeName, c.EncryptedOnly, c.EnergyPrices, c.Weather, c.AlarmLED,
	)
}

// String implements fmt.Stringer with redaction so accidental %v/%s logging never exposes secrets.
func (c Config) String() string { return c.RedactedSummary() }

func secretState(v string) string {
	if v == "" {
		return "unset"
	}
	return "[REDACTED]"
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

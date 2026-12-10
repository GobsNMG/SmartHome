package serial

// Wire protocol between the Arduino MEGA (sketch_dec9a.ino) and the Raspberry Pi.
//
// Arduino -> Pi: one JSON object per line, every 250 ms and immediately on
// events. sig is computed over the field values joined with '|', in this order:
//
//	{"seq":142,"pir":1,"t":22.5,"h":46.0,"gas":155,"rfid":"NONE","relay":0,"trigger":"INIT","lockdown":0,"sig":"9f3a"}
//	signed body: 142|1|22.5|46.0|155|NONE|0|INIT|0
//
// Pi -> Arduino: one signed command per line, only when a decision is made:
//
//	{"cmd":"UNLOCK","ms":5000,"src":"RFID_GUARDIAN","n":1234,"sig":"a3f2"}
//	{"cmd":"LOCK","n":1234,"sig":"…"}
//	{"cmd":"LOCKDOWN","val":1,"n":1234,"sig":"…"}
//
// SECURITY NOTE: fnv16 is a 16-bit non-cryptographic keyed checksum preserved
// strictly for wire compatibility with the current Arduino MEGA firmware
// (sketch_dec9a.ino). It detects line corruption and casual accidents, NOT a
// cryptographic adversary. hmac-sha256 is provided in preparation for a future
// approved firmware upgrade.

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Physical sensor validation bounds. Values outside these ranges are treated as
// sensor faults (ErrSensorOutOfRange), never as physical fire or gas alarms.
const (
	MinTempC  = -40.0
	MaxTempC  = 85.0
	MinHumPct = 0.0
	MaxHumPct = 100.0
	MinGasRaw = 0
	MaxGasRaw = 4095
)

// Triggers reported by the Arduino in "trigger" (reason of the last event).
const (
	TriggerInit           = "INIT"
	TriggerRFID           = "RFID_GUARDIAN" // unlock requested by the hub after an RFID check
	TriggerDashboard      = "DASHBOARD_UI"  // unlock/lock requested by the hub (current sketch: every command)
	TriggerGasEmergency   = "GAS_EMERGENCY" // sketch saw the gas sensor drop below its alarm level
	TriggerRFIDDetected   = "RFID_DETECTED" // a tag was read; the relay stays under Pi control
	TriggerRFIDBlocked    = "RFID_BLOCKED"  // a tag was read during lockdown
	TriggerRFIDReadFailed = "RFID_READ_FAILED"
	TriggerAutoTimeout    = "AUTO_TIMEOUT"    // unlock period elapsed, relay locked again
	TriggerLockdown       = "LOCKDOWN"        // LOCKDOWN 1 locked the relay
	TriggerLockdownReject = "LOCKDOWN_REJECT" // UNLOCK refused because lockdown is on
	TriggerLockdownClear  = "LOCKDOWN_CLEAR"
	TriggerCmdRejected    = "CMD_REJECTED" // a command failed the signature or freshness check
)

// Telemetry is one frame sent by the Arduino.
type Telemetry struct {
	Seq      uint32
	PIR      int
	Temp     *float64 // nil while the DHT sensor has no reading
	Hum      *float64
	Gas      int
	RFID     string // normalised; "NONE" if no tag
	Relay    int    // physical relay: 0 = locked, 1 = unlocked
	Trigger  string
	Lockdown int
	Sig      string
}

// wireFrame keeps the raw text of t and h because the signature is computed
// over the exact textual representation printed by the Arduino.
type wireFrame struct {
	Seq      uint32          `json:"seq"`
	PIR      int             `json:"pir"`
	T        json.RawMessage `json:"t"`
	H        json.RawMessage `json:"h"`
	Gas      int             `json:"gas"`
	RFID     string          `json:"rfid"`
	Relay    int             `json:"relay"`
	Trigger  string          `json:"trigger"`
	Lockdown int             `json:"lockdown"`
	Sig      string          `json:"sig"`
}

var (
	ErrNotFrame         = errors.New("not a telemetry frame")
	ErrMalformed        = errors.New("malformed telemetry frame")
	ErrSensorOutOfRange = errors.New("sensor value outside physical range")
)

var sigMarker = []byte(`,"sig":"`)

// ParseFrame parses one telemetry line and returns the frame and the body
// covered by the signature. Lines that do not start with '{' (boot banners,
// debug prints) return ErrNotFrame. Frames with valid framing/JSON whose
// temperature, humidity, or gas readings violate physical bounds return the
// parsed frame, signature body, and ErrSensorOutOfRange so callers can check
// signature validity before recording a sensor fault instead of a false alarm.
func ParseFrame(line []byte) (Telemetry, []byte, error) {
	var t Telemetry
	var w wireFrame
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return t, nil, ErrNotFrame
	}
	if err := json.Unmarshal(line, &w); err != nil {
		return t, nil, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	// sig must be the last field: nothing may follow it.
	i := bytes.LastIndex(line, sigMarker)
	if i < 0 || !bytes.Equal(line[i+len(sigMarker):], []byte(w.Sig+`"}`)) {
		return t, nil, fmt.Errorf("%w: sig missing or not the last field", ErrMalformed)
	}
	temp, err1 := rawNumber(w.T)
	hum, err2 := rawNumber(w.H)
	if err1 != nil || err2 != nil || !bin(w.PIR) || !bin(w.Relay) || !bin(w.Lockdown) ||
		len(w.Trigger) == 0 || len(w.Trigger) > 32 ||
		len(w.RFID) > 32 || strings.ContainsRune(w.RFID+w.Trigger, '|') {
		return t, nil, fmt.Errorf("%w: field invalid or out of range", ErrMalformed)
	}
	body := fmt.Sprintf("%d|%d|%s|%s|%d|%s|%d|%s|%d",
		w.Seq, w.PIR, w.T, w.H, w.Gas, w.RFID, w.Relay, w.Trigger, w.Lockdown)
	t = Telemetry{
		Seq:      w.Seq,
		PIR:      w.PIR,
		Temp:     temp,
		Hum:      hum,
		Gas:      w.Gas,
		RFID:     NormalizeTag(w.RFID),
		Relay:    w.Relay,
		Trigger:  w.Trigger,
		Lockdown: w.Lockdown,
		Sig:      w.Sig,
	}
	if err := ValidateSensorBounds(t); err != nil {
		return t, []byte(body), err
	}
	return t, []byte(body), nil
}

// ValidateSensorBounds checks physical bounds for temperature, humidity, and gas.
// Null DHT11 readings (Temp == nil or Hum == nil) are valid and do not fail.
func ValidateSensorBounds(t Telemetry) error {
	if t.Temp != nil && (math.IsNaN(*t.Temp) || math.IsInf(*t.Temp, 0) || *t.Temp < MinTempC || *t.Temp > MaxTempC) {
		return fmt.Errorf("%w: temperature %.2f outside [%.0f, %.0f]", ErrSensorOutOfRange, *t.Temp, MinTempC, MaxTempC)
	}
	if t.Hum != nil && (math.IsNaN(*t.Hum) || math.IsInf(*t.Hum, 0) || *t.Hum < MinHumPct || *t.Hum > MaxHumPct) {
		return fmt.Errorf("%w: humidity %.2f outside [%.0f, %.0f]", ErrSensorOutOfRange, *t.Hum, MinHumPct, MaxHumPct)
	}
	if t.Gas < MinGasRaw || t.Gas > MaxGasRaw {
		return fmt.Errorf("%w: gas %d outside [%d, %d]", ErrSensorOutOfRange, t.Gas, MinGasRaw, MaxGasRaw)
	}
	return nil
}

// rawNumber accepts a finite JSON number or null.
func rawNumber(raw json.RawMessage) (*float64, error) {
	if len(raw) == 0 {
		return nil, errors.New("missing")
	}
	if string(raw) == "null" {
		return nil, nil
	}
	v, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil, errors.New("invalid number")
	}
	return &v, nil
}

func bin(v int) bool { return v == 0 || v == 1 }

// NormalizeTag turns "de:ad be-ef" into "DEADBEEF". Empty and "NONE" mean no tag.
func NormalizeTag(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	if s == "" || s == "NONE" {
		return "NONE"
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "NONE"
	}
	return b.String()
}

// Command is a decision sent from the Pi to the Arduino.
type Command struct {
	Cmd string `json:"cmd"`
	Ms  int    `json:"ms,omitempty"`
	Src string `json:"src,omitempty"`
	Val *int   `json:"val,omitempty"`
	N   uint32 `json:"n,omitempty"` // freshness: last telemetry seq seen by the Pi
}

func CmdUnlock(ms int, src string) Command { return Command{Cmd: "UNLOCK", Ms: ms, Src: src} }
func CmdLock() Command                     { return Command{Cmd: "LOCK"} }
func CmdLockdown(on bool) Command {
	v := 0
	if on {
		v = 1
	}
	return Command{Cmd: "LOCKDOWN", Val: &v}
}

// Encode returns the unsigned command as one line, newline included (logs, tests).
func (c Command) Encode() []byte {
	b, _ := json.Marshal(c)
	return append(b, '\n')
}

// EncodeSigned returns the command line with sig appended as the last field.
func (c Command) EncodeSigned(v Verifier) []byte {
	b, _ := json.Marshal(c)
	payload := b[:len(b)-1] // without the closing brace
	return fmt.Appendf(nil, `%s,"sig":"%s"}`+"\n", payload, v.Sign(payload))
}

// VerifyCommand checks a signed command line and returns the command.
func VerifyCommand(line []byte, v Verifier) (Command, bool) {
	var c Command
	line = bytes.TrimSpace(line)
	sigLen := len(v.Sign(nil))
	i := bytes.LastIndex(line, sigMarker)
	if i < 0 || len(line) != i+len(sigMarker)+sigLen+2 || !bytes.HasSuffix(line, []byte(`"}`)) {
		return c, false
	}
	sig := string(line[i+len(sigMarker) : len(line)-2])
	if !v.Verify(line[:i], sig) || json.Unmarshal(line, &c) != nil {
		return c, false
	}
	return c, true
}

// Verifier checks and produces wire signatures for serial telemetry and commands.
type Verifier interface {
	Name() string
	Verify(body []byte, sig string) bool
	Sign(body []byte) string
}

// NewVerifier builds a verifier from configuration.
//
//	fnv16:       keyedSignature() from sketch_dec9a.ino (16-bit non-cryptographic
//	             integrity check kept strictly for current Arduino compatibility).
//	hmac:        first 2 bytes of HMAC-SHA256(secret, body), hex (legacy test option).
//	hmac-sha256: 8 bytes (64-bit / 16 hex chars) of HMAC-SHA256(secret, body), prepared
//	             for a future approved Arduino firmware migration.
//	none:        accept everything (development/test only; rejected in production).
func NewVerifier(mode, secret string) (Verifier, error) {
	switch mode {
	case "fnv16":
		if secret == "" {
			return nil, errors.New("fnv16 needs the shared secret")
		}
		v := uint16(0x811C)
		for i := 0; i < len(secret); i++ {
			v = fnvStep(v, secret[i])
		}
		return fnv16Verifier{start: fnvStep(v, '|')}, nil
	case "hmac":
		if len(secret) < 8 {
			return nil, errors.New("hmac secret must be at least 8 characters")
		}
		return hmacVerifier{key: []byte(secret), truncBytes: 2, name: "hmac"}, nil
	case "hmac-sha256":
		if len(secret) < 8 {
			return nil, errors.New("hmac-sha256 secret must be at least 8 characters")
		}
		return hmacVerifier{key: []byte(secret), truncBytes: 8, name: "hmac-sha256"}, nil
	case "none":
		return noneVerifier{}, nil
	}
	return nil, fmt.Errorf("unknown signature mode %q (fnv16, hmac, hmac-sha256, none)", mode)
}

// fnvStep mirrors fnv16Update() in sketch_dec9a.ino.
func fnvStep(v uint16, b byte) uint16 {
	v ^= uint16(b)
	return v * 0x0101
}

type fnv16Verifier struct{ start uint16 } // state after the secret and '|'

func (fnv16Verifier) Name() string { return "fnv16" }

func (f fnv16Verifier) Sign(body []byte) string {
	v := f.start
	for _, b := range body {
		v = fnvStep(v, b)
	}
	return fmt.Sprintf("%04x", v)
}

func (f fnv16Verifier) Verify(body []byte, sig string) bool {
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(sig)), []byte(f.Sign(body))) == 1
}

type hmacVerifier struct {
	key        []byte
	truncBytes int
	name       string
}

func (v hmacVerifier) Name() string { return v.name }

func (v hmacVerifier) Sign(body []byte) string {
	m := hmac.New(sha256.New, v.key)
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil)[:v.truncBytes])
}

func (v hmacVerifier) Verify(body []byte, sig string) bool {
	return hmac.Equal([]byte(strings.ToLower(sig)), []byte(v.Sign(body)))
}

type noneVerifier struct{}

func (noneVerifier) Name() string               { return "none" }
func (noneVerifier) Verify([]byte, string) bool { return true }
func (noneVerifier) Sign([]byte) string         { return "0000" }

// NewRandomHMACVerifier builds an ephemeral HMAC verifier with the provided key
// bytes, used by security self-tests to construct guaranteed-invalid signatures.
func NewRandomHMACVerifier(key []byte) Verifier {
	return hmacVerifier{key: append([]byte(nil), key...), truncBytes: 2, name: "hmac"}
}

// EncodeFrame serialises telemetry exactly like sketch_dec9a.ino and signs it.
func EncodeFrame(t Telemetry, v Verifier) []byte {
	num := func(p *float64) string {
		if p == nil {
			return "null"
		}
		return strconv.FormatFloat(*p, 'f', 1, 64)
	}
	tt, hh := num(t.Temp), num(t.Hum)
	body := fmt.Sprintf("%d|%d|%s|%s|%d|%s|%d|%s|%d", t.Seq, t.PIR, tt, hh, t.Gas, t.RFID, t.Relay, t.Trigger, t.Lockdown)
	return fmt.Appendf(nil, `{"seq":%d,"pir":%d,"t":%s,"h":%s,"gas":%d,"rfid":"%s","relay":%d,"trigger":"%s","lockdown":%d,"sig":"%s"}`+"\n",
		t.Seq, t.PIR, tt, hh, t.Gas, t.RFID, t.Relay, t.Trigger, t.Lockdown, v.Sign([]byte(body)))
}

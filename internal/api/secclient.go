package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// secClient speaks the encrypted channel (securechan.go) from the other side,
// as a phone does: an apartment's hub uses it to reach its building's alarm
// hub (buildinglink.go). Same keys, same seals, same replay counters, so the
// building trusts an apartment exactly as a home trusts a phone.

var (
	errPeerRemoved   = errors.New("the building removed this apartment")
	errPeerNoSession = errors.New("the session with the building expired")
	errPeerBadReply  = errors.New("the building's reply did not open with its key")
)

type secClient struct {
	base string // http://host:port
	http *http.Client
	priv *ecdh.PrivateKey
	peer []byte // the other hub's public key
	key  []byte // the key both share
	id   string // our id at the other hub

	mu   sync.Mutex
	sid  []byte
	skey []byte
	seq  uint64
}

func newSecClient(base string, priv *ecdh.PrivateKey, peer []byte, id string) (*secClient, error) {
	key, err := clientSecret(priv, peer)
	if err != nil {
		return nil, err
	}
	return &secClient{base: strings.TrimRight(base, "/"), http: &http.Client{}, priv: priv, peer: peer, key: key, id: id}, nil
}

// clientSecret derives, on the phone's side, the key phoneSecret derives on
// the hub's: the same exchange, the hub's key first in the label.
func clientSecret(priv *ecdh.PrivateKey, peerPub []byte) ([]byte, error) {
	pub, err := ecdh.X25519().NewPublicKey(peerPub)
	if err != nil {
		return nil, err
	}
	shared, err := priv.ECDH(pub)
	if err != nil {
		return nil, err
	}
	return hkdf.Key(sha256.New, shared, nil, secLabelStatic+string(peerPub)+string(priv.PublicKey().Bytes()), 32)
}

// apiError reads the {"error":{code,message}} a hub answers with.
func readAPIError(status int, body []byte) error {
	var env apiErrorEnvelope
	if json.Unmarshal(body, &env) == nil && env.Error.Code != "" {
		switch env.Error.Code {
		case "phone_removed":
			return errPeerRemoved
		case "session_expired":
			return errPeerNoSession
		}
		return fmt.Errorf("%s (%d %s)", env.Error.Message, status, env.Error.Code)
	}
	return fmt.Errorf("HTTP %d", status)
}

func (c *secClient) post(ctx context.Context, path, ctype string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("X-Smarthome", "1")
	return c.http.Do(req)
}

func (c *secClient) postJSON(ctx context.Context, path string, v any) (int, []byte, error) {
	b, _ := json.Marshal(v)
	res, err := c.post(ctx, path, "application/json", b)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	out, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	return res.StatusCode, out, err
}

// pair trades a pairing code for our place at the other hub. Its reply comes
// sealed with the key we expect, or it is not the hub we think.
func (c *secClient) pair(ctx context.Context, code, name string) (map[string]any, error) {
	pub := c.priv.PublicKey().Bytes()
	inner, _ := json.Marshal(map[string]string{"code": code, "name": name})
	status, body, err := c.postJSON(ctx, "/api/pair", map[string]string{
		"pub": b64.EncodeToString(pub),
		"box": b64.EncodeToString(seal(c.key, inner, []byte(secLabelPair), pub)),
	})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, readAPIError(status, body)
	}
	var out struct {
		ID  string `json:"id"`
		Box string `json:"box"`
	}
	if json.Unmarshal(body, &out) != nil {
		return nil, errPeerBadReply
	}
	box, err := b64.DecodeString(out.Box)
	if err != nil {
		return nil, errPeerBadReply
	}
	pt, err := open(c.key, box, []byte(secLabelPaired), pub)
	if err != nil {
		return nil, errPeerBadReply
	}
	var reply map[string]any
	if json.Unmarshal(pt, &reply) != nil || reply["id"] != out.ID || out.ID == "" {
		return nil, errPeerBadReply
	}
	c.id = out.ID
	return reply, nil
}

// hello opens a fresh session: both sides prove their keys and bring a
// throwaway one, so each session key is new.
func (c *secClient) hello(ctx context.Context) error {
	np := make([]byte, 32)
	if _, err := rand.Read(np); err != nil {
		return err
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	ep := eph.PublicKey().Bytes()
	status, body, err := c.postJSON(ctx, "/api/s/hello", map[string]string{
		"id":  c.id,
		"n":   b64.EncodeToString(np),
		"e":   b64.EncodeToString(ep),
		"box": b64.EncodeToString(seal(c.key, []byte("hello"), []byte(secLabelHello), []byte(c.id), np, ep)),
	})
	if err != nil {
		return err
	}
	if status == http.StatusUnauthorized && strings.Contains(string(body), "unknown phone") {
		return errPeerRemoved
	}
	if status != http.StatusOK {
		return readAPIError(status, body)
	}
	var out map[string]string
	if json.Unmarshal(body, &out) != nil {
		return errPeerBadReply
	}
	sid, err1 := b64.DecodeString(out["sid"])
	nh, err2 := b64.DecodeString(out["n"])
	he, err3 := b64.DecodeString(out["e"])
	box, err4 := b64.DecodeString(out["box"])
	if errors.Join(err1, err2, err3, err4) != nil || len(sid) != 16 {
		return errPeerBadReply
	}
	if _, err := open(c.key, box, []byte(secLabelHelloOK), []byte(c.id), np, ep, sid, nh, he); err != nil {
		return errPeerBadReply
	}
	hePub, err := ecdh.X25519().NewPublicKey(he)
	if err != nil {
		return errPeerBadReply
	}
	dh, err := eph.ECDH(hePub)
	if err != nil {
		return errPeerBadReply
	}
	skey, err := hkdf.Key(sha256.New, append(append([]byte{}, c.key...), dh...), append(append([]byte{}, np...), nh...),
		secLabelSession+string(sid)+string(ep)+string(he), 32)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.sid, c.skey, c.seq = sid, skey, 0
	c.mu.Unlock()
	return nil
}

// envelope seals one call with the next counter.
func (c *secClient) envelope(method, path string, body any) ([]byte, []byte, []byte, uint64, error) {
	in := map[string]any{"m": method, "p": path}
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, nil, nil, 0, err
		}
		in["b"] = json.RawMessage(b)
	}
	pt, _ := json.Marshal(in)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sid == nil {
		return nil, nil, nil, 0, errPeerNoSession
	}
	c.seq++
	seq := c.seq
	env := append(append([]byte{}, c.sid...), u64(seq)...)
	env = append(env, seal(c.skey, pt, []byte(secLabelReq), c.sid, u64(seq))...)
	return env, c.sid, c.skey, seq, nil
}

// call runs one route at the other hub, sealed both ways.
func (c *secClient) call(ctx context.Context, method, path string, body any) (int, []byte, error) {
	env, sid, skey, seq, err := c.envelope(method, path, body)
	if err != nil {
		return 0, nil, err
	}
	res, err := c.post(ctx, "/api/s", "text/plain", []byte(b64.EncodeToString(env)))
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	text, err := io.ReadAll(io.LimitReader(res.Body, int64(b64.EncodedLen(secMaxResponse))+64))
	if err != nil {
		return 0, nil, err
	}
	if res.StatusCode != http.StatusOK {
		return 0, nil, readAPIError(res.StatusCode, text)
	}
	box, err := b64.DecodeString(strings.TrimSpace(string(text)))
	if err != nil {
		return 0, nil, errPeerBadReply
	}
	pt, err := open(skey, box, []byte(secLabelRes), sid, u64(seq))
	if err != nil || len(pt) < 4 {
		return 0, nil, errPeerBadReply
	}
	n := binary.BigEndian.Uint32(pt[:4])
	if uint64(n) > uint64(len(pt)-4) {
		return 0, nil, errPeerBadReply
	}
	var head struct {
		S int `json:"s"`
	}
	if json.Unmarshal(pt[4:4+n], &head) != nil {
		return 0, nil, errPeerBadReply
	}
	return head.S, pt[4+n:], nil
}

// stream opens the other hub's sealed live stream and hands over each event
// until the stream ends; quiet for longer than idle means it is gone.
func (c *secClient) stream(ctx context.Context, path string, idle time.Duration, on func(event string, data []byte)) error {
	env, sid, skey, seq, err := c.envelope(http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	res, err := c.post(ctx, "/api/s/stream", "text/plain", []byte(b64.EncodeToString(env)))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		return readAPIError(res.StatusCode, body)
	}
	alive := time.AfterFunc(idle, cancel)
	defer alive.Stop()
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var n uint64
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		alive.Reset(idle)
		box, err := b64.DecodeString(line)
		if err != nil {
			return errPeerBadReply
		}
		n++
		msg, err := open(skey, box, []byte(secLabelSSE), sid, u64(seq), u64(n))
		if err != nil {
			return errPeerBadReply
		}
		event, data := "", []byte(nil)
		for _, l := range strings.Split(string(msg), "\n") {
			if v, ok := strings.CutPrefix(l, "event: "); ok {
				event = v
			} else if v, ok := strings.CutPrefix(l, "data: "); ok {
				data = []byte(v)
			}
		}
		on(event, data)
	}
	if err := sc.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	if ctx.Err() != nil && res.Request.Context().Err() != nil {
		return errors.New("the building's stream went quiet")
	}
	return errors.New("the building closed the stream")
}

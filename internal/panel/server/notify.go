package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/secrets"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

const (
	channelEmail    = "email"
	channelTelegram = "telegram"
	channelWebhook  = "webhook"

	notifyTimeout = 20 * time.Second
	telegramBase  = "https://api.telegram.org"
)

var (
	hostRe     = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	chatIDRe   = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z0-9_]{5,32})$`)
	botTokenRe = regexp.MustCompile(`^[0-9]{3,15}:[A-Za-z0-9_-]{20,64}$`)
)

// channelConfig is the non-secret part of a channel; only the fields of its type are kept.
type channelConfig struct {
	Host          string `json:"host,omitempty" validate:"max=253"`
	Port          int    `json:"port,omitempty" validate:"min=0,max=65535"`
	Security      string `json:"security,omitempty" validate:"omitempty,oneof=starttls tls"`
	Username      string `json:"username,omitempty" validate:"max=128"`
	From          string `json:"from,omitempty" validate:"max=254"`
	To            string `json:"to,omitempty" validate:"max=254"`
	ChatID        string `json:"chat_id,omitempty" validate:"max=40"`
	AllowInsecure bool   `json:"allow_insecure,omitempty"` // webhook: http to localhost
}

// channelSecrets are sealed at rest and never returned. Empty fields on update keep the stored value.
type channelSecrets struct {
	Password      string `json:"password,omitempty" validate:"max=256"`
	BotToken      string `json:"bot_token,omitempty" validate:"max=128"`
	URL           string `json:"url,omitempty" validate:"max=2048"`
	SigningSecret string `json:"signing_secret,omitempty" validate:"max=256"`
}

// Channel is a notification destination. SecretsSet says which secrets are stored.
type Channel struct {
	ID         int64           `json:"id"`
	Name       string          `json:"name"`
	Type       string          `json:"type"`
	Enabled    bool            `json:"enabled"`
	Config     channelConfig   `json:"config"`
	SecretsSet map[string]bool `json:"secrets_set"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`

	secret []byte
}

type channelReq struct {
	Name    string         `json:"name" validate:"required,max=64"`
	Type    string         `json:"type" validate:"required,oneof=email telegram webhook"`
	Enabled *bool          `json:"enabled"` // default true
	Config  channelConfig  `json:"config"`
	Secrets channelSecrets `json:"secrets"`
}

const channelCols = `id, name, type, enabled, config, secret, created_at, updated_at`

func scanChannel(r scanner) (*Channel, error) {
	var c Channel
	var cfg string
	var created, updated int64
	if err := r.Scan(&c.ID, &c.Name, &c.Type, &c.Enabled, &cfg, &c.secret, &created, &updated); err != nil {
		return nil, err
	}
	json.Unmarshal([]byte(cfg), &c.Config)
	c.CreatedAt, c.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	c.SecretsSet = map[string]bool{}
	return &c, nil
}

// Notifier manages notification channels, seals their secrets, and delivers events.
type Notifier struct {
	db           *sql.DB
	sealer       *secrets.Sealer
	now          func() time.Time
	client       *http.Client
	dial         func(ctx context.Context, network, addr string) (net.Conn, error)
	tlsConf      *tls.Config // base config (tests add root CAs); nil = system roots
	telegramBase string
}

// NewNotifier builds a Notifier. sealer protects channel secrets.
func NewNotifier(db *sql.DB, sealer *secrets.Sealer, now func() time.Time) *Notifier {
	if sealer == nil {
		sealer = &secrets.Sealer{}
	}
	if now == nil {
		now = time.Now
	}
	d := &net.Dialer{Timeout: 10 * time.Second}
	return &Notifier{
		db:           db,
		sealer:       sealer,
		now:          now,
		client:       newNotifyClient(nil),
		dial:         d.DialContext,
		telegramBase: telegramBase,
	}
}

// newNotifyClient builds the outbound HTTP client. Redirects are never followed,
// so a channel cannot be bounced to another host.
func newNotifyClient(rt http.RoundTripper) *http.Client {
	if rt == nil {
		rt = &http.Transport{Proxy: nil, TLSHandshakeTimeout: 10 * time.Second, DisableKeepAlives: true}
	}
	return &http.Client{
		Transport:     rt,
		Timeout:       notifyTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// withSecretFlags opens the sealed secrets only to learn which are set.
func (n *Notifier) withSecretFlags(c *Channel) *Channel {
	if s, err := n.openSecrets(c); err == nil {
		c.SecretsSet = map[string]bool{}
		for k, v := range map[string]string{"password": s.Password, "bot_token": s.BotToken, "url": s.URL, "signing_secret": s.SigningSecret} {
			if v != "" {
				c.SecretsSet[k] = true
			}
		}
	}
	return c
}

func (n *Notifier) openSecrets(c *Channel) (channelSecrets, error) {
	var s channelSecrets
	if len(c.secret) == 0 {
		return s, nil
	}
	raw, err := n.sealer.OpenCtxOrLegacy("notify", c.secret)
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(raw, &s)
}

func (n *Notifier) channels(onlyEnabled bool) ([]*Channel, error) {
	q := `SELECT ` + channelCols + ` FROM notification_channels`
	if onlyEnabled {
		q += ` WHERE enabled = 1`
	}
	rows, err := n.db.Query(q + ` ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Channel{}
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetChannel returns a single notification channel by ID.
func (n *Notifier) GetChannel(id int64) (*Channel, error) {
	ch, err := scanChannel(n.db.QueryRow(`SELECT `+channelCols+` FROM notification_channels WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, api.Err(fiber.StatusNotFound, "not_found", "channel not found")
	}
	return ch, err
}

// ListChannels returns all notification channels with secret presence flags.
func (n *Notifier) ListChannels() ([]*Channel, error) {
	list, err := n.channels(false)
	if err != nil {
		return nil, err
	}
	for _, ch := range list {
		n.withSecretFlags(ch)
	}
	return list, nil
}

// EnabledCount returns the number of enabled notification channels.
func (n *Notifier) EnabledCount() (int, error) {
	var count int
	err := n.db.QueryRow(`SELECT COUNT(*) FROM notification_channels WHERE enabled = 1`).Scan(&count)
	return count, err
}

// validWebhookURL: https always; http only for localhost when allowInsecure is set.
func validWebhookURL(raw string, allowInsecure bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Hostname() == "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		h := u.Hostname()
		return allowInsecure && (h == "localhost" || h == "127.0.0.1" || h == "::1")
	}
	return false
}

// build merges the request with the stored channel (nil on create) and validates the result.
func (n *Notifier) build(in channelReq, prev *Channel) (channelConfig, channelSecrets, error) {
	cfg, sec := in.Config, in.Secrets
	if prev != nil && prev.Type == in.Type {
		old, err := n.openSecrets(prev)
		if err != nil {
			return cfg, sec, err
		}
		for _, p := range []struct {
			dst *string
			src string
		}{{&sec.Password, old.Password}, {&sec.BotToken, old.BotToken}, {&sec.URL, old.URL}, {&sec.SigningSecret, old.SigningSecret}} {
			if *p.dst == "" {
				*p.dst = p.src
			}
		}
	}
	var keepCfg channelConfig
	var keepSec channelSecrets
	switch in.Type {
	case channelEmail:
		if !hostRe.MatchString(cfg.Host) && net.ParseIP(cfg.Host) == nil {
			return cfg, sec, api.FieldErr("config.host", "must be a host name or IP address")
		}
		if cfg.Port < 1 {
			return cfg, sec, api.FieldErr("config.port", "must be between 1 and 65535")
		}
		if cfg.Security == "" {
			return cfg, sec, api.FieldErr("config.security", "must be starttls or tls")
		}
		if !rpc.ValidEmail(cfg.From) {
			return cfg, sec, api.FieldErr("config.from", "must be a valid email address")
		}
		if !rpc.ValidEmail(cfg.To) {
			return cfg, sec, api.FieldErr("config.to", "must be a valid email address")
		}
		if strings.ContainsAny(cfg.Username, "\r\n\x00") {
			return cfg, sec, api.FieldErr("config.username", "is invalid")
		}
		if cfg.Username != "" && sec.Password == "" {
			return cfg, sec, api.FieldErr("secrets.password", "is required with a username")
		}
		keepCfg = channelConfig{Host: cfg.Host, Port: cfg.Port, Security: cfg.Security, Username: cfg.Username, From: cfg.From, To: cfg.To}
		if cfg.Username != "" {
			keepSec.Password = sec.Password
		}
	case channelTelegram:
		if !chatIDRe.MatchString(cfg.ChatID) {
			return cfg, sec, api.FieldErr("config.chat_id", "must be a numeric chat id or @channelname")
		}
		if !botTokenRe.MatchString(sec.BotToken) {
			return cfg, sec, api.FieldErr("secrets.bot_token", "must be a bot token like 123456:ABC...")
		}
		keepCfg, keepSec = channelConfig{ChatID: cfg.ChatID}, channelSecrets{BotToken: sec.BotToken}
	case channelWebhook:
		if !validWebhookURL(sec.URL, cfg.AllowInsecure) {
			return cfg, sec, api.FieldErr("secrets.url", "must be an https URL (http only for localhost with allow_insecure)")
		}
		keepCfg, keepSec = channelConfig{AllowInsecure: cfg.AllowInsecure}, channelSecrets{URL: sec.URL, SigningSecret: sec.SigningSecret}
	}
	return keepCfg, keepSec, nil
}

func (n *Notifier) store(in channelReq, prev *Channel) (cfg string, secret []byte, err error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return "", nil, api.FieldErr("name", "is required")
	}
	c, s, err := n.build(in, prev)
	if err != nil {
		return "", nil, err
	}
	var id int64 = -1
	if prev != nil {
		id = prev.ID
	}
	var one int
	if n.db.QueryRow(`SELECT 1 FROM notification_channels WHERE name = ? AND id != ?`, in.Name, id).Scan(&one) == nil {
		return "", nil, api.FieldErr("name", "is already used by another channel")
	}
	raw, _ := json.Marshal(s)
	if secret, err = n.sealer.SealCtx("notify", raw); err != nil {
		if errors.Is(err, secrets.ErrNoKey) {
			return "", nil, api.Err(fiber.StatusServiceUnavailable, "no_key", "storing secrets is not available: no key file is configured")
		}
		log.Printf("monitor: seal: %v", err)
		return "", nil, err
	}
	cb, _ := json.Marshal(c)
	return string(cb), secret, nil
}

// CreateChannel validates, seals secrets, and persists a new notification channel.
func (n *Notifier) CreateChannel(in channelReq) (*Channel, error) {
	cfg, secret, err := n.store(in, nil)
	if err != nil {
		return nil, err
	}
	now := n.now().Unix()
	res, err := n.db.Exec(`INSERT INTO notification_channels (name, type, enabled, config, secret, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		strings.TrimSpace(in.Name), in.Type, in.Enabled == nil || *in.Enabled, cfg, secret, now, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	out, err := scanChannel(n.db.QueryRow(`SELECT `+channelCols+` FROM notification_channels WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	return n.withSecretFlags(out), nil
}

// UpdateChannel validates, seals secrets, and updates an existing notification channel.
func (n *Notifier) UpdateChannel(id int64, in channelReq) (*Channel, error) {
	prev, err := n.GetChannel(id)
	if err != nil {
		return nil, err
	}
	cfg, secret, err := n.store(in, prev)
	if err != nil {
		return nil, err
	}
	if _, err := n.db.Exec(`UPDATE notification_channels SET name = ?, type = ?, enabled = ?, config = ?, secret = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(in.Name), in.Type, in.Enabled == nil || *in.Enabled, cfg, secret, n.now().Unix(), prev.ID); err != nil {
		return nil, err
	}
	out, err := scanChannel(n.db.QueryRow(`SELECT `+channelCols+` FROM notification_channels WHERE id = ?`, prev.ID))
	if err != nil {
		return nil, err
	}
	return n.withSecretFlags(out), nil
}

// DeleteChannel deletes a notification channel by ID.
func (n *Notifier) DeleteChannel(id int64) error {
	ch, err := n.GetChannel(id)
	if err != nil {
		return err
	}
	_, err = n.db.Exec(`DELETE FROM notification_channels WHERE id = ?`, ch.ID)
	return err
}

// ChannelTest is the result of a test send; Error is a fixed token.
type ChannelTest struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

// TestChannel sends a test notification to the channel with the given ID.
func (n *Notifier) TestChannel(ctx context.Context, id int64) (ChannelTest, error) {
	ch, err := n.GetChannel(id)
	if err != nil {
		return ChannelTest{}, err
	}
	tok := n.sendTo(ctx, ch, Event{Event: "test", Key: "test", Status: "ok", Message: "Test notification from the panel", TS: n.now()})
	if tok != "" {
		log.Printf("monitor: test channel %d (%s): %s", ch.ID, ch.Type, tok)
	}
	return ChannelTest{OK: tok == "", Error: tok}, nil
}

// Notify delivers ev to every enabled channel and reports whether at least one succeeded.
func (n *Notifier) Notify(ctx context.Context, ev Event) bool {
	chans, err := n.channels(true)
	if err != nil || len(chans) == 0 {
		return false
	}
	var wg sync.WaitGroup
	var okAny sync.Map
	for _, ch := range chans {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if tok := n.sendTo(ctx, ch, ev); tok != "" {
				log.Printf("monitor: channel %d (%s): %s", ch.ID, ch.Type, tok)
			} else {
				okAny.Store(ch.ID, true)
			}
		}()
	}
	wg.Wait()
	sent := false
	okAny.Range(func(_, _ any) bool { sent = true; return false })
	return sent
}

// ---- HTTP handlers ----

type notifyHandler struct {
	ntf *Notifier
}

func (h *notifyHandler) listChannels(c fiber.Ctx) error {
	list, err := h.ntf.ListChannels()
	if err != nil {
		return err
	}
	return api.OK(c, list)
}

func (h *notifyHandler) createChannel(c fiber.Ctx) error {
	in, err := api.Bind[channelReq](c)
	if err != nil {
		return err
	}
	out, err := h.ntf.CreateChannel(in)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: out})
}

func (h *notifyHandler) updateChannel(c fiber.Ctx) error {
	id, err := idParam(c, "channel")
	if err != nil {
		return err
	}
	in, err := api.Bind[channelReq](c)
	if err != nil {
		return err
	}
	out, err := h.ntf.UpdateChannel(id, in)
	if err != nil {
		return err
	}
	return api.OK(c, out)
}

func (h *notifyHandler) deleteChannel(c fiber.Ctx) error {
	id, err := idParam(c, "channel")
	if err != nil {
		return err
	}
	if err := h.ntf.DeleteChannel(id); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}

func (h *notifyHandler) testChannel(c fiber.Ctx) error {
	id, err := idParam(c, "channel")
	if err != nil {
		return err
	}
	res, err := h.ntf.TestChannel(c.Context(), id)
	if err != nil {
		return err
	}
	return api.OK(c, res)
}

// ---- delivery ----

// sendTo delivers ev and returns "" or a fixed error token (never remote or library text,
// which could quote a URL or token).
func (n *Notifier) sendTo(ctx context.Context, ch *Channel, ev Event) string {
	sec, err := n.openSecrets(ch)
	if err != nil {
		if errors.Is(err, secrets.ErrNoKey) {
			return "no_key"
		}
		return "secret_unreadable"
	}
	ctx, cancel := context.WithTimeout(ctx, notifyTimeout)
	defer cancel()
	switch ch.Type {
	case channelEmail:
		return n.email(ctx, ch.Config, sec, ev)
	case channelTelegram:
		return n.telegram(ctx, ch.Config, sec, ev)
	case channelWebhook:
		return n.webhook(ctx, ch.Config, sec, ev)
	}
	return "unknown_type"
}

func (n *Notifier) post(ctx context.Context, target string, body []byte, hdr map[string]string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return "bad_url"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "lemp-panel")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := n.client.Do(req)
	if err != nil {
		return "request_failed" // err quotes the URL, which holds the token
	}
	io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Sprintf("http_%dxx", res.StatusCode/100)
	}
	return ""
}

func (n *Notifier) webhook(ctx context.Context, cfg channelConfig, sec channelSecrets, ev Event) string {
	if !validWebhookURL(sec.URL, cfg.AllowInsecure) {
		return "bad_url"
	}
	body, _ := json.Marshal(map[string]string{"event": ev.Event, "check": ev.Key, "status": ev.Status,
		"message": ev.Message, "ts": ev.TS.UTC().Format(time.RFC3339)})
	hdr := map[string]string{}
	if sec.SigningSecret != "" {
		mac := hmac.New(sha256.New, []byte(sec.SigningSecret))
		mac.Write(body)
		hdr["X-Signature-256"] = "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}
	return n.post(ctx, sec.URL, body, hdr)
}

func (n *Notifier) telegram(ctx context.Context, cfg channelConfig, sec channelSecrets, ev Event) string {
	if !botTokenRe.MatchString(sec.BotToken) {
		return "bad_token"
	}
	body, _ := json.Marshal(map[string]string{"chat_id": cfg.ChatID, "text": "[meow panel] " + ev.Message})
	return n.post(ctx, n.telegramBase+"/bot"+sec.BotToken+"/sendMessage", body, nil)
}

func (n *Notifier) email(ctx context.Context, cfg channelConfig, sec channelSecrets, ev Event) string {
	tc := &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12}
	if n.tlsConf != nil {
		tc = n.tlsConf.Clone()
		tc.ServerName = cfg.Host
	}
	conn, err := n.dial(ctx, "tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)))
	if err != nil {
		return "connect_failed"
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(notifyTimeout))
	if cfg.Security == "tls" {
		t := tls.Client(conn, tc)
		if err := t.HandshakeContext(ctx); err != nil {
			return "tls_failed"
		}
		conn = t
	}
	c, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		return "smtp_failed"
	}
	defer c.Close()
	if cfg.Security == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return "tls_failed"
		}
		if err := c.StartTLS(tc); err != nil {
			return "tls_failed"
		}
	}
	if cfg.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", cfg.Username, sec.Password, cfg.Host)); err != nil {
			return "auth_failed"
		}
	}
	if c.Mail(cfg.From) != nil || c.Rcpt(cfg.To) != nil {
		return "smtp_failed"
	}
	w, err := c.Data()
	if err != nil {
		return "smtp_failed"
	}
	msg := "From: " + cfg.From + "\r\nTo: " + cfg.To + "\r\nSubject: [meow panel] " + ev.Message +
		"\r\nDate: " + ev.TS.UTC().Format(time.RFC1123Z) + "\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" +
		ev.Message + "\r\n\r\nTime: " + ev.TS.UTC().Format(time.RFC3339) + "\r\n"
	if _, err := w.Write([]byte(msg)); err != nil || w.Close() != nil {
		return "smtp_failed"
	}
	c.Quit()
	return ""
}

package alerting

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/security"
	"github.com/flier268/homelab-backup/internal/types"
)

// Level is the severity of an event. A webhook receives the events at or
// above its min_level.
type Level int

const (
	Info Level = iota + 1
	Warning
	Error
)

// String is the config.yaml name of the level.
func (l Level) String() string {
	switch l {
	case Info:
		return "info"
	case Warning:
		return "warning"
	case Error:
		return "error"
	}
	return "unknown"
}

// LevelNames are the accepted values of alert.webhooks[].min_level, lowest
// first.
var LevelNames = []string{"info", "warning", "error"}

// ParseLevel returns the level named s.
func ParseLevel(s string) (Level, bool) {
	switch s {
	case "info":
		return Info, true
	case "warning":
		return Warning, true
	case "error":
		return Error, true
	}
	return 0, false
}

// Event names. Each has a fixed level (EventLevels).
const (
	EventBackupSuccess      = "backup.success"
	EventBackupFailed       = "backup.failed"
	EventMaintenanceSuccess = "maintenance.success"
	EventMaintenanceFailed  = "maintenance.failed"
	EventCheckSuccess       = "check.success"
	EventCheckFailed        = "check.failed"
	EventStatusOK           = "status.ok"
	EventStatusAlert        = "status.alert"
	EventUnitFailed         = "unit.failed"
	// EventTest is sent by "backupctl notify test" and the web UI; it
	// ignores min_level, events and enabled.
	EventTest = "test"
)

// EventLevels maps every event that alert.webhooks[].events may name to
// its level.
var EventLevels = map[string]Level{
	EventBackupSuccess:      Info,
	EventBackupFailed:       Error,
	EventMaintenanceSuccess: Info,
	EventMaintenanceFailed:  Error,
	EventCheckSuccess:       Info,
	EventCheckFailed:        Error,
	EventStatusOK:           Info,
	EventStatusAlert:        Warning,
	EventUnitFailed:         Error,
}

// EventNames returns the names of EventLevels, sorted.
func EventNames() []string {
	names := make([]string, 0, len(EventLevels))
	for name := range EventLevels {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Webhook types (alert.webhooks[].type).
const (
	TypeDiscord  = "discord"
	TypeSlack    = "slack"
	TypeTeams    = "teams"
	TypeTelegram = "telegram"
	TypeNtfy     = "ntfy"
	TypeGotify   = "gotify"
	TypeGeneric  = "generic"
	// TypeCloudEvents is a CloudEvents 1.0 structured JSON event.
	TypeCloudEvents = "cloudevents"
	// TypeCustom renders a request from method, content_type and a body
	// template (custom.go).
	TypeCustom = "custom"
)

// WebhookTypes are the accepted values of alert.webhooks[].type.
var WebhookTypes = []string{TypeDiscord, TypeSlack, TypeTeams, TypeTelegram, TypeNtfy, TypeGotify, TypeGeneric,
	TypeCloudEvents, TypeCustom}

// WebhookFields are the accepted fields of one alert.webhooks entry.
var WebhookFields = []string{"name", "type", "url_file", "min_level", "events", "enabled", "method", "content_type", "body"}

// DefaultMinLevel is min_level when a webhook does not set it.
const DefaultMinLevel = Warning

// Webhook is one validated alert.webhooks entry.
type Webhook struct {
	Name     string
	Type     string
	URLFile  string
	MinLevel Level
	// Events, when not empty, limits the webhook to these events.
	Events  []string
	Enabled bool
	// Method, ContentType and Body (a text/template) are for TypeCustom.
	Method, ContentType, Body string
}

// Wants reports whether the webhook receives ev.
func (h Webhook) Wants(ev Event) bool {
	if ev.Name == EventTest {
		return true
	}
	if !h.Enabled || ev.Level < h.MinLevel {
		return false
	}
	return len(h.Events) == 0 || slices.Contains(h.Events, ev.Name)
}

// ValidateWebhooks checks the value of alert.webhooks and returns the
// webhooks. Messages name the entry ("alert.webhooks[1].type ...").
func ValidateWebhooks(v any) ([]Webhook, error) {
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("alert.webhooks must be a list")
	}
	var hooks []Webhook
	names := map[string]bool{}
	for i, item := range list {
		where := fmt.Sprintf("alert.webhooks[%d]", i)
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s must be a mapping", where)
		}
		var unknown []string
		for key := range entry {
			if !slices.Contains(WebhookFields, key) {
				unknown = append(unknown, key)
			}
		}
		if len(unknown) > 0 {
			sort.Strings(unknown)
			return nil, fmt.Errorf("unsupported %s fields: [%s]", where, strings.Join(unknown, ", "))
		}
		h := Webhook{MinLevel: DefaultMinLevel, Enabled: true}
		if raw, present := entry["name"]; present {
			if _, isString := raw.(string); !isString {
				return nil, fmt.Errorf("%s.name must be a string; quote it (YAML reads yes, no, on and off as true or false)", where)
			}
		}
		h.Name, _ = entry["name"].(string)
		if !validName(h.Name) {
			return nil, fmt.Errorf("%s.name must be 1-64 letters, digits, '.', '_' or '-'", where)
		}
		if names[h.Name] {
			return nil, fmt.Errorf("%s.name %q is used by another webhook", where, h.Name)
		}
		names[h.Name] = true
		where = fmt.Sprintf("alert.webhooks[%d] (%s)", i, h.Name)
		h.Type, _ = entry["type"].(string)
		if !slices.Contains(WebhookTypes, h.Type) {
			return nil, fmt.Errorf("%s.type must be one of %s", where, strings.Join(WebhookTypes, ", "))
		}
		h.URLFile, _ = entry["url_file"].(string)
		if !strings.HasPrefix(h.URLFile, "/") {
			return nil, fmt.Errorf("%s.url_file must be an absolute path", where)
		}
		if raw, present := entry["min_level"]; present {
			s, _ := raw.(string)
			level, ok := ParseLevel(s)
			if !ok {
				return nil, fmt.Errorf("%s.min_level must be one of %s", where, strings.Join(LevelNames, ", "))
			}
			h.MinLevel = level
		}
		if raw, present := entry["events"]; present && raw != nil {
			events, ok := raw.([]any)
			if !ok {
				return nil, fmt.Errorf("%s.events must be a list of event names", where)
			}
			for _, e := range events {
				name, _ := e.(string)
				if _, known := EventLevels[name]; !known {
					return nil, fmt.Errorf("%s.events: unknown event %v; known events: %s",
						where, e, strings.Join(EventNames(), ", "))
				}
				if !slices.Contains(h.Events, name) {
					h.Events = append(h.Events, name)
				}
			}
		}
		if raw, present := entry["enabled"]; present {
			enabled, ok := raw.(bool)
			if !ok {
				return nil, fmt.Errorf("%s.enabled must be true or false", where)
			}
			h.Enabled = enabled
		}
		if err := validateCustom(&h, entry, where); err != nil {
			return nil, err
		}
		hooks = append(hooks, h)
	}
	return hooks, nil
}

// validateCustom reads method, content_type and body, which only a custom
// webhook may set.
func validateCustom(h *Webhook, entry map[string]any, where string) error {
	for _, field := range customFields {
		raw, present := entry[field]
		if !present || raw == nil {
			continue
		}
		if h.Type != TypeCustom {
			return fmt.Errorf("%s.%s is only for type custom", where, field)
		}
		s, ok := raw.(string)
		if !ok {
			return fmt.Errorf("%s.%s must be a string", where, field)
		}
		switch field {
		case "method":
			s = strings.ToUpper(strings.TrimSpace(s))
			if !slices.Contains(CustomMethods, s) {
				return fmt.Errorf("%s.method must be one of %s", where, strings.Join(CustomMethods, ", "))
			}
			h.Method = s
		case "content_type":
			if strings.ContainsAny(s, "\r\n") {
				return fmt.Errorf("%s.content_type must be one line", where)
			}
			h.ContentType = strings.TrimSpace(s)
		case "body":
			if err := checkTemplate("body", s); err != nil {
				return fmt.Errorf("%s.body %v", where, err)
			}
			h.Body = s
		}
	}
	if h.Method == "GET" && h.Body != "" {
		return fmt.Errorf("%s.body cannot be sent with method GET; put the values in the URL template", where)
	}
	return nil
}

func validName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// Webhooks returns the webhooks of a validated configuration. An invalid
// alert.webhooks (which validation already refused) gives none.
func Webhooks(c types.GlobalConfig) []Webhook {
	alert, _ := c["alert"].(map[string]any)
	hooks, err := ValidateWebhooks(alert["webhooks"])
	if err != nil {
		return nil
	}
	return hooks
}

// Event is one notification.
type Event struct {
	Name  string
	Level Level
	// Title is one line; Message may have several and is cut to fit each
	// service's limits.
	Title   string
	Message string
	// Service is the service ID the event is about, or "".
	Service string
	Time    time.Time
}

// NewEvent returns the event name with its level and the current time.
func NewEvent(name, title, message, service string) Event {
	level, ok := EventLevels[name]
	if !ok {
		level = Info
	}
	return Event{Name: name, Level: level, Title: title, Message: message, Service: service, Time: now()}
}

// now is replaced by tests.
var now = time.Now

// request is one HTTP POST to a webhook.
type request struct {
	URL         string
	Method      string // "" is POST
	ContentType string // "" sends no Content-Type
	Header      map[string]string
	Body        []byte
}

// sendWebhook is replaced by tests.
var sendWebhook = postRequest

// postRequest sends one request. Its errors never contain the URL: it is
// a credential.
func postRequest(r request) error {
	ctx, cancel := errs.InterruptContext()
	defer cancel()
	method := r.Method
	if method == "" {
		method = http.MethodPost
	}
	var body io.Reader
	if r.Body != nil {
		body = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(ctx, method, r.URL, body)
	if err != nil {
		return fmt.Errorf("bad request")
	}
	if r.ContentType != "" {
		req.Header.Set("Content-Type", r.ContentType)
	}
	req.Header.Set("User-Agent", "homelab-backup")
	for k, v := range r.Header {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		if errs.InterruptPending() {
			// Concurrent deliveries race for the one interrupt; the losers
			// still report an interrupted request, never a delivery.
			if interrupt := errs.TakeInterrupt(); interrupt != nil {
				return interrupt
			}
			return fmt.Errorf("request interrupted")
		}
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			if urlErr.Timeout() {
				return fmt.Errorf("request timed out after %s", NotifyTimeout)
			}
			return fmt.Errorf("request failed: %s", redact(urlErr.Err.Error(), r.URL))
		}
		return fmt.Errorf("request failed")
	}
	defer resp.Body.Close()
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		detail := strings.Join(strings.Fields(strings.ToValidUTF8(string(reply), "�")), " ")
		if detail = cut(redact(detail, r.URL), 200); detail != "" {
			return fmt.Errorf("HTTP status %d: %s", resp.StatusCode, detail)
		}
		return fmt.Errorf("HTTP status %d", resp.StatusCode)
	}
	return nil
}

// redact removes the URL's path and query (which hold the token) from text.
func redact(text, raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return text
	}
	for _, secret := range []string{raw, u.RawQuery, u.EscapedPath()} {
		if len(secret) > 1 {
			text = strings.ReplaceAll(text, secret, "…")
		}
	}
	return text
}

// cut shortens text to at most limit characters, ending with "…" when cut.
func cut(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := []rune(text)
	return string(runes[:limit-1]) + "…"
}

// cutMessage keeps the start of text within limit characters; a cut
// message says so on its last line.
func cutMessage(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	const note = "\n… (truncated)"
	runes := []rune(text)
	return string(runes[:limit-utf8.RuneCountInString(note)]) + note
}

// ReadWebhookURL returns the URL in a webhook's url_file and the HTTP
// headers on the lines after it. The file must be root-owned and private
// (0600 or stricter): the URL and headers are credentials.
func ReadWebhookURL(h Webhook) (string, map[string]string, error) {
	text, err := security.ReadControlText(h.URLFile, security.ControlFileOptions{Private: true})
	if err != nil {
		if errs.Is(err, errs.NotFound) {
			return "", nil, fmt.Errorf("URL file is missing: %s", h.URLFile)
		}
		// %w keeps the security check's suggested fix (errs.Suggestion).
		return "", nil, fmt.Errorf("URL file is unusable: %s: %w", h.URLFile, err)
	}
	raw, headers, err := parseURLFile(h.Type, text)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %v", h.URLFile, err)
	}
	return raw, headers, nil
}

// CheckWebhookURL reports what is wrong with raw as the URL of a webhook
// of type kind, without repeating the URL. A custom webhook's URL may be a
// template; it is checked as rendered for a sample event.
func CheckWebhookURL(kind, raw string) error {
	if kind == TypeCustom && isTemplate(raw) {
		rendered, err := renderURL(raw, "host", sampleEvent)
		if err != nil {
			return err
		}
		raw = rendered
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("does not contain an http or https URL")
	}
	if kind == TypeTelegram && u.Query().Get("chat_id") == "" {
		return fmt.Errorf("a telegram URL needs ?chat_id=…: https://api.telegram.org/bot<token>/sendMessage?chat_id=<chat>")
	}
	return nil
}

// Emit sends ev to every webhook that wants it, concurrently, and returns
// how many delivered it. Nothing is printed when no webhook wants it;
// problems are WARNING lines on stderr, never errors. An interrupt stays
// pending (errs.KeepPending).
func Emit(c types.GlobalConfig, ev Event) int {
	var targets []Webhook
	for _, h := range Webhooks(c) {
		if h.Wants(ev) {
			targets = append(targets, h)
		}
	}
	if len(targets) == 0 {
		return 0
	}
	host := hostID(c)
	results := deliverAll(targets, host, ev)
	delivered := 0
	for i, err := range results {
		if err == nil {
			delivered++
			continue
		}
		if errs.KeepPending(err) {
			continue
		}
		warn("webhook %s (%s) delivery failed for %s: %s", targets[i].Name, targets[i].Type, ev.Name,
			err.Error()+errs.Suggestion(err))
	}
	return delivered
}

// SendTest sends a test event to the webhook named name (every webhook when
// name is ""), ignoring its filters. It returns one result per webhook, in
// configuration order.
func SendTest(c types.GlobalConfig, name string) ([]TestResult, error) {
	return sendTest(c, name, nil)
}

// SendTestDraft sends a test notification with draft, an unsaved
// alert.webhooks entry, to the URL file of the saved webhook of the same
// name: the editor tests a template before config.yaml is saved, and the
// URL file always comes from the saved configuration.
func SendTestDraft(c types.GlobalConfig, draft map[string]any) (TestResult, error) {
	name, _ := draft["name"].(string)
	var saved *Webhook
	for _, h := range Webhooks(c) {
		if h.Name == name {
			saved = &h
			break
		}
	}
	if saved == nil {
		return TestResult{}, fmt.Errorf("no webhook named %s in the saved alert.webhooks; save config.yaml and set its URL first", errs.Quote(name))
	}
	entry := map[string]any{}
	for k, v := range draft {
		entry[k] = v
	}
	entry["url_file"] = saved.URLFile
	hooks, err := ValidateWebhooks([]any{entry})
	if err != nil {
		return TestResult{}, err
	}
	results, err := sendTest(c, name, &hooks[0])
	if err != nil {
		return TestResult{}, err
	}
	return results[0], nil
}

func sendTest(c types.GlobalConfig, name string, draft *Webhook) ([]TestResult, error) {
	var targets []Webhook
	if draft != nil {
		targets = []Webhook{*draft}
	}
	for _, h := range Webhooks(c) {
		if draft == nil && (name == "" || h.Name == name) {
			targets = append(targets, h)
		}
	}
	if len(targets) == 0 {
		if name == "" {
			return nil, fmt.Errorf("no webhooks are configured in alert.webhooks")
		}
		return nil, fmt.Errorf("no webhook named %s in alert.webhooks", errs.Quote(name))
	}
	host := hostID(c)
	ev := NewEvent(EventTest, fmt.Sprintf("homelab-backup on %s: test notification", host),
		"This is a test notification from homelab-backup. If you can read it, the webhook works.", "")
	results := deliverAll(targets, host, ev)
	out := make([]TestResult, len(targets))
	for i, h := range targets {
		out[i] = TestResult{Name: h.Name, Type: h.Type, Err: results[i]}
	}
	return out, nil
}

// TestResult is the outcome of SendTest for one webhook.
type TestResult struct {
	Name, Type string
	Err        error
}

func hostID(c types.GlobalConfig) string {
	if s, _ := c["host_id"].(string); s != "" {
		return s
	}
	return "?"
}

func deliverAll(targets []Webhook, host string, ev Event) []error {
	results := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, h := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = deliver(h, host, ev)
		}()
	}
	wg.Wait()
	return results
}

func deliver(h Webhook, host string, ev Event) error {
	raw, headers, err := ReadWebhookURL(h)
	if err != nil {
		return err
	}
	req, err := buildRequest(h, raw, host, ev)
	if err != nil {
		return err
	}
	if len(headers) > 0 {
		merged := map[string]string{}
		for k, v := range req.Header {
			merged[k] = v
		}
		for k, v := range headers {
			if strings.EqualFold(k, "Content-Type") {
				req.ContentType = v
				continue
			}
			merged[k] = v
		}
		req.Header = merged
	}
	return sendWebhook(req)
}

// Colours per level: green, amber, red.
func levelColor(l Level) int {
	switch l {
	case Error:
		return 0xD32F2F
	case Warning:
		return 0xF59E0B
	}
	return 0x0F766E
}

func levelEmoji(l Level) string {
	switch l {
	case Error:
		return "🔴"
	case Warning:
		return "🟠"
	}
	return "🟢"
}

func jsonRequest(target string, v any) (request, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return request{}, err
	}
	return request{URL: target, ContentType: "application/json", Body: body}, nil
}

// buildRequest renders ev in the format of the webhook type. Limits are
// each service's documented maximums with some margin.
func buildRequest(h Webhook, target, host string, ev Event) (request, error) {
	stamp := ev.Time.UTC().Format(time.RFC3339)
	message := ev.Message
	kind := h.Type
	switch kind {
	case TypeCustom:
		return customRequest(h, target, host, ev)
	case TypeCloudEvents:
		return cloudEvent(target, host, ev)
	case TypeDiscord:
		// Embed: title 256, description 4096, 6000 in total.
		fields := []map[string]any{
			{"name": "Host", "value": cut(host, 1000), "inline": true},
			{"name": "Level", "value": ev.Level.String(), "inline": true},
			{"name": "Event", "value": ev.Name, "inline": true},
		}
		if ev.Service != "" {
			fields = append(fields, map[string]any{"name": "Service", "value": cut(ev.Service, 1000), "inline": true})
		}
		embed := map[string]any{
			"title":     cut(ev.Title, 250),
			"color":     levelColor(ev.Level),
			"timestamp": stamp,
			"fields":    fields,
			"footer":    map[string]any{"text": "homelab-backup"},
		}
		if message != "" {
			embed["description"] = "```\n" + cutMessage(message, 3500) + "\n```"
		}
		return jsonRequest(target, map[string]any{
			"username":         "homelab-backup",
			"embeds":           []any{embed},
			"allowed_mentions": map[string]any{"parse": []string{}},
		})
	case TypeSlack:
		// Works with Slack, Mattermost and Rocket.Chat incoming webhooks.
		attachment := map[string]any{
			"color":    fmt.Sprintf("#%06X", levelColor(ev.Level)),
			"title":    cut(ev.Title, 250),
			"fallback": cut(ev.Title, 250),
			"footer":   fmt.Sprintf("homelab-backup · %s · %s", host, ev.Name),
			"ts":       ev.Time.Unix(),
		}
		if message != "" {
			attachment["text"] = "```" + cutMessage(message, 3000) + "```"
		}
		return jsonRequest(target, map[string]any{
			"text":        levelEmoji(ev.Level) + " " + cut(ev.Title, 250),
			"attachments": []any{attachment},
		})
	case TypeTeams:
		// Teams Workflows ("When a Teams webhook request is received")
		// accept Adaptive Cards only; the message stays far below 28 KB.
		color := map[Level]string{Info: "Good", Warning: "Warning", Error: "Attention"}[ev.Level]
		facts := []map[string]string{
			{"title": "Host", "value": host},
			{"title": "Level", "value": ev.Level.String()},
			{"title": "Event", "value": ev.Name},
		}
		if ev.Service != "" {
			facts = append(facts, map[string]string{"title": "Service", "value": ev.Service})
		}
		facts = append(facts, map[string]string{"title": "Time", "value": stamp})
		body := []any{
			map[string]any{"type": "TextBlock", "text": cut(ev.Title, 250), "weight": "Bolder",
				"size": "Medium", "color": color, "wrap": true},
			map[string]any{"type": "FactSet", "facts": facts},
		}
		if message != "" {
			body = append(body, map[string]any{"type": "TextBlock", "text": cutMessage(message, 8000),
				"wrap": true, "fontType": "Monospace", "spacing": "Medium"})
		}
		return jsonRequest(target, map[string]any{
			"type": "message",
			"attachments": []any{map[string]any{
				"contentType": "application/vnd.microsoft.card.adaptive",
				"contentUrl":  nil,
				"content": map[string]any{
					"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
					"type":    "AdaptiveCard",
					"version": "1.4",
					"body":    body,
					"msteams": map[string]any{"width": "Full"},
				},
			}},
		})
	case TypeTelegram:
		// sendMessage: text up to 4096 characters; plain text, no parse_mode.
		u, _ := url.Parse(target)
		text := levelEmoji(ev.Level) + " " + ev.Title
		if message != "" {
			text += "\n\n" + message
		}
		return jsonRequest(target, map[string]any{
			"chat_id":                  u.Query().Get("chat_id"),
			"text":                     cutMessage(text, 4000),
			"disable_web_page_preview": true,
		})
	case TypeNtfy:
		priority := map[Level]string{Info: "3", Warning: "4", Error: "5"}[ev.Level]
		tag := map[Level]string{Info: "white_check_mark", Warning: "warning", Error: "rotating_light"}[ev.Level]
		text := message
		if text == "" {
			text = ev.Title
		}
		return request{
			URL: target, ContentType: "text/plain; charset=utf-8",
			Header: map[string]string{
				// Header values must stay on one line.
				"Title":    cut(strings.Join(strings.Fields(ev.Title), " "), 250),
				"Priority": priority,
				"Tags":     tag + ",homelab-backup",
			},
			Body: []byte(cutMessage(text, 3500)),
		}, nil
	case TypeGotify:
		priority := map[Level]int{Info: 2, Warning: 5, Error: 8}[ev.Level]
		text := message
		if text == "" {
			text = ev.Title
		}
		return jsonRequest(target, map[string]any{
			"title": cut(ev.Title, 250), "message": cutMessage(text, 8000), "priority": priority,
		})
	case TypeGeneric:
		payload := map[string]any{
			"source": "homelab-backup", "host": host, "event": ev.Name,
			"level": ev.Level.String(), "title": ev.Title, "message": cutMessage(message, 16000),
			"time": stamp, "service": nil,
		}
		if ev.Service != "" {
			payload["service"] = ev.Service
		}
		return jsonRequest(target, payload)
	}
	return request{}, fmt.Errorf("unsupported webhook type %s", kind)
}

// BackupResult emits backup.success, or backup.failed with detail (the
// error's message when ""), for one service backup. label is the
// service's display label. An interrupt is not a result and emits nothing.
func BackupResult(c types.GlobalConfig, service, label string, err error, detail string) {
	host := hostID(c)
	if err == nil {
		Emit(c, NewEvent(EventBackupSuccess,
			fmt.Sprintf("homelab-backup on %s: backup of %s succeeded", host, label), "", service))
		return
	}
	if errs.Is(err, errs.UserInterrupt) {
		return
	}
	if detail == "" {
		detail = err.Error()
	}
	Emit(c, NewEvent(EventBackupFailed,
		fmt.Sprintf("homelab-backup on %s: backup of %s failed", host, label), detail, service))
}

// CommandResult emits success, or failed with detail (the error's message
// when ""), for a repository command such as maintenance or check; what
// names it in the title. An interrupt emits nothing.
func CommandResult(c types.GlobalConfig, success, failed, what string, err error, detail string) {
	host := hostID(c)
	if err == nil {
		Emit(c, NewEvent(success, fmt.Sprintf("homelab-backup on %s: %s succeeded", host, what), "", ""))
		return
	}
	if errs.Is(err, errs.UserInterrupt) {
		return
	}
	if detail == "" {
		detail = err.Error()
	}
	Emit(c, NewEvent(failed, fmt.Sprintf("homelab-backup on %s: %s failed", host, what), detail, ""))
}

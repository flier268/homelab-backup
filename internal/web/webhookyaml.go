package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/flier268/homelab-backup/internal/config"
	"github.com/flier268/homelab-backup/internal/errs"
)

// webhookKeys is the order of the fields of a written webhook.
var webhookKeys = []string{"name", "type", "url_file", "min_level", "events", "enabled", "method", "content_type", "body"}

// yamlQuote is s as a double-quoted YAML scalar (a JSON string).
func yamlQuote(s string) string {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(out.String(), "\n")
}

// renderWebhook returns entry as one item of a block sequence whose dashes
// are at column indent (0-based).
func renderWebhook(entry map[string]any, indent int) string {
	var b strings.Builder
	lead := strings.Repeat(" ", indent) + "- "
	inner := strings.Repeat(" ", indent+2)
	for _, key := range webhookKeys {
		v, ok := entry[key]
		if !ok {
			continue
		}
		b.WriteString(lead + key + ":")
		lead = inner
		switch v := v.(type) {
		case bool:
			if v {
				b.WriteString(" true\n")
			} else {
				b.WriteString(" false\n")
			}
		case []any:
			items := make([]string, len(v))
			for i, item := range v {
				s, _ := item.(string)
				items[i] = yamlQuote(s)
			}
			b.WriteString(" [" + strings.Join(items, ", ") + "]\n")
		case string:
			if !literalBlock(v) {
				b.WriteString(" " + yamlQuote(v) + "\n")
				break
			}
			b.WriteString(" |")
			if !strings.HasSuffix(v, "\n") {
				b.WriteString("-")
			}
			b.WriteString("\n")
			for _, line := range strings.Split(strings.TrimSuffix(v, "\n"), "\n") {
				if line != "" {
					b.WriteString(inner + "  " + line)
				}
				b.WriteString("\n")
			}
		}
	}
	return b.String()
}

// literalBlock reports whether s reads back unchanged from a "|" block (a
// multi-line body template stays readable that way).
func literalBlock(s string) bool {
	if !strings.Contains(strings.TrimSuffix(s, "\n"), "\n") || strings.HasSuffix(s, "\n\n") ||
		strings.HasPrefix(s, " ") || strings.HasPrefix(s, "\n") {
		return false
	}
	for _, r := range s {
		if r != '\n' && (r < ' ' || r > '~' && r < 0xa0 || r == 0x2028 || r == 0x2029 || r == 0xfeff) {
			return false
		}
	}
	return true
}

var errWebhookLayout = errs.Invalidf("the alert section is written in a layout that cannot be edited in place (for example [{...}]); edit config.yaml as text")

// editWebhook returns the config.yaml text with item index of
// alert.webhooks replaced by entry (nil: removed); index == the number of
// webhooks appends. Every line outside that item is kept, comments
// included. The result is parsed again and refused unless the item is the
// only difference, so no other setting can change.
func editWebhook(text string, index int, entry map[string]any) (string, error) {
	want, err := config.ParseYAML(text)
	if err != nil {
		return "", errs.Invalidf("invalid YAML: %w", err)
	}
	updated, err := spliceWebhook(text, index, entry)
	if err != nil {
		return "", err
	}
	got, err := config.ParseYAML(updated)
	if err != nil {
		return "", errWebhookLayout
	}
	alert, err := alertSection(want)
	if err != nil {
		return "", err
	}
	old, _ := alert["webhooks"].([]any)
	list := append([]any{}, old[:min(index, len(old))]...)
	if entry != nil {
		list = append(list, entry)
	}
	if index+1 < len(old) {
		list = append(list, old[index+1:]...)
	}
	alert["webhooks"] = list
	// An emptied list is written as a bare "webhooks:" (null).
	if gotRoot, ok := got.(map[string]any); ok && len(list) == 0 {
		if gotAlert, ok := gotRoot["alert"].(map[string]any); ok && gotAlert["webhooks"] == nil {
			gotAlert["webhooks"] = list
		}
	}
	if !reflect.DeepEqual(want, got) {
		return "", errWebhookLayout
	}
	return updated, nil
}

// mapValue returns the key and value nodes of key in a mapping node (the
// last one, like ParseYAML), or nil.
func mapValue(m *yaml.Node, key string) (k, v *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if n := m.Content[i]; n.Kind == yaml.ScalarNode && n.Value == key {
			k, v = n, m.Content[i+1]
		}
	}
	return k, v
}

// emptyValue reports whether v is null, [] or {}.
func emptyValue(v *yaml.Node) bool {
	return v.Kind == yaml.ScalarNode && v.Tag == "!!null" ||
		(v.Kind == yaml.SequenceNode || v.Kind == yaml.MappingNode) && v.Style&yaml.FlowStyle != 0 && len(v.Content) == 0
}

func indentOf(line string) int { return len(line) - len(strings.TrimLeft(line, " ")) }

// alertSection is the alert mapping of a parsed config.yaml, added when it
// is missing or null.
func alertSection(parsed any) (map[string]any, error) {
	root, ok := parsed.(map[string]any)
	if !ok {
		return nil, errs.Invalidf("the file is not a YAML mapping")
	}
	alert, _ := root["alert"].(map[string]any)
	if alert == nil {
		alert = map[string]any{}
		root["alert"] = alert
	}
	return alert, nil
}

// configLines is config.yaml as lines (each with its newline) and nodes.
type configLines struct {
	lines []string
	root  *yaml.Node // a block mapping
}

func parseLines(text string) (*configLines, error) {
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	loader, err := yaml.NewLoader(strings.NewReader(text))
	if err != nil {
		return nil, errs.Invalidf("invalid YAML: %w", err)
	}
	var doc yaml.Node
	if err := loader.Load(&doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, errs.Invalidf("invalid YAML: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode ||
		doc.Content[0].Style&yaml.FlowStyle != 0 {
		return nil, errWebhookLayout
	}
	lines := strings.SplitAfter(strings.TrimSuffix(text, "\n"), "\n")
	lines[len(lines)-1] += "\n"
	return &configLines{lines, doc.Content[0]}, nil
}

// splice returns the text with lines [from, to) replaced by block.
func (c *configLines) splice(from, to int, block string) string {
	return strings.Join(c.lines[:from], "") + block + strings.Join(c.lines[to:], "")
}

// openKey turns "key: []", "key: {}" or "key: null" into "key:".
func (c *configLines) openKey(k *yaml.Node) {
	line := c.lines[k.Line-1]
	at := k.Column - 1 + len(k.Value)
	if at > len(line) {
		return
	}
	for _, empty := range []string{"[]", "{}", "null", "~"} {
		rest := strings.TrimLeft(strings.TrimPrefix(line[at:], ":"), " ")
		if after, ok := strings.CutPrefix(rest, empty); ok {
			c.lines[k.Line-1] = strings.TrimRight(line[:at]+":"+after, " \n") + "\n"
			return
		}
	}
}

// insertAlert adds block, the lines of one alert field at column 2, as the
// first field of alert. ok is false when alert has fields already.
func (c *configLines) insertAlert(key, alert *yaml.Node, block string) (string, bool) {
	if key == nil {
		return c.splice(len(c.lines), len(c.lines), "alert:\n"+block), true
	}
	if emptyValue(alert) {
		c.openKey(key)
		return c.splice(key.Line, key.Line, block), true
	}
	return "", false
}

// editNotifyURLFile returns the config.yaml text with
// alert.notify_url_file set to path ("": removed). Like editWebhook it
// keeps every other line and refuses a result that differs elsewhere.
func editNotifyURLFile(text, path string) (string, error) {
	want, err := config.ParseYAML(text)
	if err != nil {
		return "", errs.Invalidf("invalid YAML: %w", err)
	}
	section, err := alertSection(want)
	if err != nil {
		return "", err
	}
	if path == "" {
		delete(section, "notify_url_file")
	} else {
		section["notify_url_file"] = path
	}
	updated, err := spliceNotifyURLFile(text, path)
	if err != nil {
		return "", err
	}
	if got, err := config.ParseYAML(updated); err != nil || !reflect.DeepEqual(want, got) {
		return "", errWebhookLayout
	}
	return updated, nil
}

func spliceNotifyURLFile(text, path string) (string, error) {
	c, err := parseLines(text)
	if err != nil {
		return "", err
	}
	const name = "notify_url_file"
	alertKey, alert := mapValue(c.root, "alert")
	line := func(indent int) string {
		return strings.Repeat(" ", indent) + name + ": " + yamlQuote(path)
	}
	if out, ok := c.insertAlert(alertKey, alert, line(2)+"\n"); ok {
		return out, nil
	}
	if alert.Kind != yaml.MappingNode || alert.Style&yaml.FlowStyle != 0 {
		return "", errWebhookLayout
	}
	indent := alert.Content[0].Column - 1
	key, value := mapValue(alert, name)
	switch {
	case key == nil:
		return c.splice(alertKey.Line, alertKey.Line, line(indent)+"\n"), nil
	case path != "":
		block := line(indent)
		if value.LineComment != "" {
			block += " " + value.LineComment
		}
		return c.splice(key.Line-1, key.Line, block+"\n"), nil
	case len(alert.Content) == 2:
		// A bare "alert:" is null, which config.yaml does not allow.
		head := c.lines[alertKey.Line-1]
		at := alertKey.Column + len(alertKey.Value)
		c.lines[alertKey.Line-1] = head[:at] + " {}" + head[at:]
	}
	return c.splice(key.Line-1, key.Line, ""), nil
}

func spliceWebhook(text string, index int, entry map[string]any) (string, error) {
	c, err := parseLines(text)
	if err != nil {
		return "", err
	}
	lines, splice := c.lines, c.splice
	alertKey, alert := mapValue(c.root, "alert")
	if out, ok := c.insertAlert(alertKey, alert, "  webhooks:\n"+renderWebhook(entry, 4)); ok {
		return out, nil
	}
	if alert.Kind != yaml.MappingNode || alert.Style&yaml.FlowStyle != 0 || len(alert.Content) == 0 {
		return "", errWebhookLayout
	}
	indent := alert.Content[0].Column - 1
	key, hooks := mapValue(alert, "webhooks")
	if key == nil {
		return splice(alertKey.Line, alertKey.Line,
			strings.Repeat(" ", indent)+"webhooks:\n"+renderWebhook(entry, indent+2)), nil
	}
	if emptyValue(hooks) {
		c.openKey(key)
		return splice(key.Line, key.Line, renderWebhook(entry, indent+2)), nil
	}
	if hooks.Kind != yaml.SequenceNode || hooks.Style&yaml.FlowStyle != 0 {
		return "", errWebhookLayout
	}

	dash := hooks.Column - 1
	// itemRange is the lines of item i: from its dash to its last line
	// indented deeper than the dash. What follows (blank lines, comments at
	// the dash's column) belongs to the next item or key.
	itemRange := func(i int) (int, int, bool) {
		start := hooks.Content[i].Line - 1
		for start >= key.Line && !(indentOf(lines[start]) == dash && strings.HasPrefix(lines[start][dash:], "-")) {
			start--
		}
		if start < key.Line {
			return 0, 0, false
		}
		end := start + 1
		for j := end; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) == "" {
				continue
			}
			if indentOf(lines[j]) <= dash {
				break
			}
			end = j + 1
		}
		return start, end, true
	}
	n := len(hooks.Content)
	start, end, ok := itemRange(min(index, n-1))
	if !ok {
		return "", errWebhookLayout
	}
	if index >= n {
		start = end
	}
	block := ""
	if entry != nil {
		block = renderWebhook(entry, dash)
	}
	return splice(start, end, block), nil
}

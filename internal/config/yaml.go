package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/security"
)

// YAMLError is yaml.YAMLError: the text is not a loadable YAML document.
var YAMLError = errs.NewKind("YAMLError", errs.Exception)

// maxYAMLDepth bounds recursion through nested collections and aliases, so a
// self-referencing anchor cannot overflow the stack.
const maxYAMLDepth = 512

// LoadYAML ports common.load_yaml. With protected set the file is read
// through security.ReadControlText (root-owned, not writable by others);
// otherwise it is read as plain UTF-8 text. An empty document, or one whose
// top-level value is falsy (null, false, 0, "", [] or {}), yields an empty
// map, as Python's "yaml.safe_load(f) or {}" does.
func LoadYAML(path string, protected bool) (any, error) {
	var text string
	if protected {
		var err error
		if text, err = security.ReadControlText(path, security.ControlFileOptions{}); err != nil {
			return nil, err
		}
	} else {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, errs.FromOS(err)
		}
		if !utf8.Valid(data) {
			return nil, errs.Value("%s is not valid UTF-8", path)
		}
		text = string(data)
	}
	return ParseYAML(text)
}

// ParseYAML decodes one YAML document with PyYAML safe_load semantics where
// they matter for backupctl documents:
//
//   - plain yes/no/on/off/true/false in lower, Capitalised or UPPER case are
//     booleans, as values and as keys (YAML 1.1);
//   - a duplicate mapping key is not an error, the last one wins;
//   - an empty or comment-only document, or a falsy top-level value, is an
//     empty mapping; a stream with a second document is an error;
//   - anchors, aliases and "<<" merges work, and explicit keys override
//     merged ones;
//   - mappings are map[string]any, sequences []any, integers int, floats
//     float64, null nil, quoted scalars strings, timestamps time.Time. An
//     integer that does not fit an int stays uint64 or becomes float64.
//   - a non-string scalar key (1, on, null) becomes its source text as the
//     key, so no validation can mistake it for a field name; a sequence or
//     mapping used as a key is an error, as in PyYAML.
//
// Everything else (octal 010, 0o17, 1e3, base-60) follows the library.
func ParseYAML(text string) (any, error) {
	dec, err := yaml.NewLoader(strings.NewReader(text))
	if err != nil {
		return nil, errs.Errorf(YAMLError, "invalid YAML: %v", err)
	}
	var doc yaml.Node
	if err := dec.Load(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return map[string]any{}, nil
		}
		return nil, errs.Errorf(YAMLError, "invalid YAML: %v", err)
	}
	var second yaml.Node
	if err := dec.Load(&second); err == nil {
		return nil, errs.Errorf(YAMLError, "invalid YAML: expected a single document in the stream")
	} else if !errors.Is(err, io.EOF) {
		return nil, errs.Errorf(YAMLError, "invalid YAML: %v", err)
	}
	value, err := convert(&doc, 0)
	if err != nil {
		return nil, errs.Errorf(YAMLError, "invalid YAML: %v", err)
	}
	if falsy(value) {
		return map[string]any{}, nil
	}
	return value, nil
}

func falsy(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case bool:
		return !x
	case int:
		return x == 0
	case float64:
		return x == 0
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// yaml11Bool lists the spellings PyYAML resolves to booleans.
var yaml11Bool = map[string]bool{
	"yes": true, "Yes": true, "YES": true, "true": true, "True": true, "TRUE": true, "on": true, "On": true, "ON": true,
	"no": false, "No": false, "NO": false, "false": false, "False": false, "FALSE": false, "off": false, "Off": false, "OFF": false,
}

// safeTags are the explicit tags safe_load knows that ParseYAML supports;
// any other (!!python/..., !!set, local tags) is an error as in PyYAML.
var safeTags = map[string]bool{
	"!!str": true, "!!int": true, "!!float": true, "!!bool": true, "!!null": true,
	"!!seq": true, "!!map": true, "!!timestamp": true, "!!binary": true, "!!merge": true,
}

func convert(n *yaml.Node, depth int) (any, error) {
	if depth > maxYAMLDepth {
		return nil, fmt.Errorf("line %d: document nests too deeply", n.Line)
	}
	if n.Style&yaml.TaggedStyle != 0 && !safeTags[n.Tag] {
		return nil, fmt.Errorf("line %d: unsupported tag %s", n.Line, n.Tag)
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return convert(n.Content[0], depth+1)
	case yaml.AliasNode:
		return convert(n.Alias, depth+1)
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := convert(c, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		return convertMapping(n, depth)
	case yaml.ScalarNode:
		return convertScalar(n)
	}
	return nil, fmt.Errorf("line %d: unsupported YAML node", n.Line)
}

func convertMapping(n *yaml.Node, depth int) (any, error) {
	out := map[string]any{}
	// PyYAML puts merged entries before the node's own pairs; a later "<<"
	// key overrides an earlier one, and within a list of merged mappings
	// the earlier mapping wins. Explicit pairs come last.
	var merges []*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		if k := n.Content[i]; k.Kind == yaml.ScalarNode && k.Tag == "!!merge" {
			merges = append(merges, n.Content[i+1])
		}
	}
	for _, src := range merges {
		for src.Kind == yaml.AliasNode {
			src = src.Alias
		}
		var maps []*yaml.Node
		switch src.Kind {
		case yaml.MappingNode:
			maps = []*yaml.Node{src}
		case yaml.SequenceNode:
			for j := len(src.Content) - 1; j >= 0; j-- {
				m := src.Content[j]
				for m.Kind == yaml.AliasNode {
					m = m.Alias
				}
				if m.Kind != yaml.MappingNode {
					return nil, fmt.Errorf("line %d: cannot merge a non-mapping", m.Line)
				}
				maps = append(maps, m)
			}
		default:
			return nil, fmt.Errorf("line %d: cannot merge a non-mapping", src.Line)
		}
		for _, m := range maps {
			v, err := convertMapping(m, depth+1)
			if err != nil {
				return nil, err
			}
			for k, e := range v.(map[string]any) {
				out[k] = e
			}
		}
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if k.Kind == yaml.ScalarNode && k.Tag == "!!merge" {
			continue
		}
		key, err := convertKey(k)
		if err != nil {
			return nil, err
		}
		v, err := convert(n.Content[i+1], depth+1)
		if err != nil {
			return nil, err
		}
		out[key] = v
	}
	return out, nil
}

func convertKey(k *yaml.Node) (string, error) {
	for k.Kind == yaml.AliasNode {
		k = k.Alias
	}
	if k.Kind != yaml.ScalarNode {
		return "", fmt.Errorf("line %d: a collection cannot be a mapping key", k.Line)
	}
	v, err := convertScalar(k)
	if err != nil {
		return "", err
	}
	if s, ok := v.(string); ok {
		return s, nil
	}
	if k.Style&yaml.TaggedStyle != 0 {
		// "!!null version: 1" is the key None in PyYAML, never "version".
		return "", fmt.Errorf("line %d: a tagged non-string key is not supported", k.Line)
	}
	return k.Value, nil
}

func convertScalar(n *yaml.Node) (any, error) {
	plain := n.Style&(yaml.TaggedStyle|yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) == 0
	switch n.Tag {
	case "!!str":
		if b, ok := yaml11Bool[n.Value]; ok && plain {
			return b, nil
		}
		return n.Value, nil
	case "!!null":
		return nil, nil
	case "!!binary":
		data, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(n.Value), ""))
		if err != nil {
			return nil, fmt.Errorf("line %d: invalid !!binary: %v", n.Line, err)
		}
		return data, nil
	case "!!bool", "!!float", "!!int", "!!timestamp":
		var v any
		if err := n.Decode(&v); err != nil {
			return nil, fmt.Errorf("line %d: %v", n.Line, err)
		}
		switch x := v.(type) {
		case int64:
			return int(x), nil
		case time.Time:
			return x, nil
		}
		return v, nil
	}
	return n.Value, nil
}

package yamlvalue

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/lazysnail1024/k8s-crd-toolkit/yamlview"
	yamlv3 "gopkg.in/yaml.v3"
	"sigs.k8s.io/yaml"
)

func plainIdentifierKey(n *yamlv3.Node) (string, bool) {
	key := n.Value
	if n.Kind != yamlv3.ScalarNode || n.Tag != "!!str" || n.Style != 0 || n.Anchor != "" || len(key) == 0 || len(key) > 128 {
		return "", false
	}
	for i := range len(key) {
		if c := key[i]; c != '_' && !(c >= 'a' && c <= 'z') && !(c >= 'A' && c <= 'Z') && !(i > 0 && (c == '-' || c >= '0' && c <= '9')) {
			return "", false
		}
	}
	if len(key) <= 5 {
		switch strings.ToLower(key) {
		case "y", "n", "yes", "no", "on", "off", "true", "false", "null":
			return "", false
		}
	}
	return key, true
}
func strictScalar(n *yamlv3.Node) (any, error) {
	if n == nil || n.Kind != yamlv3.ScalarNode || (n.Tag != "" && !strings.HasPrefix(n.LongTag(), "tag:yaml.org,2002:")) {
		return nil, projErr("Only standard YAML scalars can establish values")
	}
	if len(n.Value) > 1024*1024 {
		return nil, budgetErr("scalar exceeds 1 MiB limit")
	}
	if n.Tag == "!!str" && n.Style&(yamlv3.TaggedStyle|yamlv3.DoubleQuotedStyle|yamlv3.SingleQuotedStyle|yamlv3.LiteralStyle|yamlv3.FoldedStyle) != 0 {
		return n.Value, nil
	}
	text := n.Value
	if n.Style&yamlv3.TaggedStyle != 0 {
		quoted, _ := json.Marshal(n.Value)
		text = n.ShortTag() + " " + string(quoted)
	}
	data, err := yaml.YAMLToJSONStrict([]byte(text))
	if err != nil {
		return nil, projErr("Scalar cannot be projected safely: " + err.Error())
	}
	value, err := decodeJSONNumber(data)
	if err != nil {
		return nil, err
	}
	switch value.(type) {
	case map[string]any, []any:
		return nil, projErr("Scalar decoding changed its structural kind")
	}
	return value, nil
}
func selectedFields(ctx context.Context, root *yamlv3.Node, names []string) map[string]string {
	remaining, active := maxProjectionNodes, map[*yamlv3.Node]bool{}
	resolve := func(n *yamlv3.Node) *yamlv3.Node {
		for seen := map[*yamlv3.Node]bool{}; n != nil && n.Kind == yamlv3.AliasNode; n = n.Alias {
			if remaining--; remaining < 0 || seen[n] || ctx.Err() != nil {
				return nil
			}
			seen[n] = true
		}
		return n
	}
	var selectField func(*yamlv3.Node, string, int) (*yamlv3.Node, bool)
	selectField = func(n *yamlv3.Node, name string, depth int) (*yamlv3.Node, bool) {
		if remaining--; n == nil || remaining < 0 || depth > 256 || ctx.Err() != nil || active[n] {
			return nil, false
		}
		active[n] = true
		defer delete(active, n)
		if n.Kind == yamlv3.AliasNode {
			return selectField(n.Alias, name, depth+1)
		}
		if n.Kind != yamlv3.MappingNode || n.Tag != "!!map" {
			return nil, false
		}
		var found, merge *yamlv3.Node
		merges := 0
		for i := 0; i+1 < len(n.Content); i += 2 {
			if remaining--; remaining < 0 || ctx.Err() != nil {
				return nil, false
			}
			if isMergeKey(n.Content[i]) {
				merge, merges = n.Content[i+1], merges+1
				continue
			}
			if decoded, err := strictScalar(resolve(n.Content[i])); err != nil {
				return nil, false
			} else if keyName, ok := decoded.(string); !ok || (keyName == name && found != nil) {
				return nil, false
			} else if keyName == name {
				found = n.Content[i+1]
			}
		}
		if found != nil || merges == 0 {
			return found, true
		}
		if merge = resolve(merge); merges != 1 || merge == nil {
			return nil, false
		}
		if merge.Kind != yamlv3.SequenceNode {
			return selectField(merge, name, depth+1)
		}
		for _, c := range merge.Content {
			if v, ok := selectField(c, name, depth+1); !ok || v != nil {
				return v, ok
			}
		}
		return nil, true
	}
	out := map[string]string{}
	for _, name := range names {
		if n, ok := selectField(root, name, 0); ok {
			if v, err := strictScalar(resolve(n)); err == nil {
				if text, _ := v.(string); text != "" {
					out[name] = text
				}
			}
		}
	}
	return out
}
func recoverFields(ctx context.Context, raw string, syntax yamlview.Node) *yamlv3.Node {
	var names []string
	seen, nodes := map[string]bool{}, 3
	var collect func(yamlview.Node, int) bool
	collect = func(n yamlview.Node, depth int) bool {
		if nodes++; nodes > maxProjectionNodes || depth+2 > 256 || ctx.Err() != nil {
			return false
		}
		if n.Kind() == yamlview.Alias {
			if name, ok := strings.CutPrefix(n.Raw(), "*"); !ok || name == "" {
				return false
			} else if !seen[name] {
				seen[name], names, nodes = true, append(names, name), nodes+1
			}
		}
		for _, m := range n.Members() {
			if !collect(m.Key, depth+1) || !collect(m.Value, depth+1) {
				return false
			}
		}
		for _, c := range n.Elements() {
			if !collect(c, depth+1) {
				return false
			}
		}
		return nodes <= maxProjectionNodes
	}
	if !collect(syntax, 0) || len(names) == 0 {
		return nil
	}
	var header, body strings.Builder
	started, marker, ended := false, false, false
	for _, line := range strings.SplitAfter(raw, "\n") {
		if line == "" {
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		trim := strings.TrimSpace(line)
		isMark := func(m string) bool {
			return strings.HasPrefix(line, m) && (len(line) == 3 || strings.ContainsRune(" \t\r\n", rune(line[3])))
		}
		switch {
		case strings.HasPrefix(line, "%"):
			if started || marker {
				return nil
			}
			header.WriteString(line)
			continue
		case isMark("---"):
			if started || marker || ended {
				return nil
			}
			marker, line, trim = true, strings.TrimLeft(line[3:], " \t"), strings.TrimSpace(strings.TrimLeft(line[3:], " \t"))
		case isMark("..."):
			if tail := strings.TrimSpace(line[3:]); tail != "" && !strings.HasPrefix(tail, "#") {
				return nil
			}
			ended = true
			continue
		}
		if content := trim != "" && !strings.HasPrefix(trim, "#"); ended {
			if content {
				return nil
			}
			continue
		} else {
			started = started || content
		}
		if body.WriteString("  " + line); body.Len()+header.Len() > 5*1024*1024 {
			return nil
		}
	}
	var text strings.Builder
	text.WriteString(header.String() + "---\n-\n")
	for _, name := range names {
		text.WriteString("  - &" + name + " null\n")
	}
	text.WriteString("-\n" + body.String())
	var recovered yamlv3.Node
	if text.Len() > 5*1024*1024 || ctx.Err() != nil || yamlv3.Unmarshal([]byte(text.String()), &recovered) != nil || ctx.Err() != nil || len(recovered.Content) != 1 {
		return nil
	}
	if w := recovered.Content[0]; w.Kind == yamlv3.SequenceNode && len(w.Content) == 2 {
		return w.Content[1]
	}
	return nil
}

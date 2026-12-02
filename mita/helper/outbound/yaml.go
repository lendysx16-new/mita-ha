package outbound

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"mita/helper/errs"
)

var clashDocument = regexp.MustCompile("(?m)^proxies\\s*:")

func DecodeYAML(source string) (json.RawMessage, error) {
	if len(source) > 2*1024*1024 {
		return nil, errs.Invalidf("subscription response exceeds 2 MiB")
	}
	decoder := yaml.NewDecoder(strings.NewReader(source))
	var root yaml.Node
	if err := decoder.Decode(&root); err != nil {
		return nil, errs.Invalidf("Clash subscription YAML is invalid")
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errs.Invalidf("Clash subscription YAML is invalid")
	}
	type item struct {
		node  *yaml.Node
		depth int
	}
	pending := []item{{&root, 0}}
	count := 0
	for len(pending) > 0 {
		entry := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		count++
		if entry.depth > 64 || count > 100000 {
			return nil, errs.Invalidf("Clash subscription YAML is too complex")
		}
		node := entry.node
		if node.Kind == yaml.AliasNode || node.Anchor != "" || node.Tag == "!!merge" {
			return nil, errs.Invalidf("Clash subscription cannot use YAML aliases")
		}
		switch node.Kind {
		case yaml.DocumentNode:
		case yaml.MappingNode:
			if node.Tag != "!!map" {
				return nil, errs.Invalidf("Clash subscription YAML is invalid")
			}
			keys := map[string]bool{}
			for i := 0; i < len(node.Content); i += 2 {
				key := node.Content[i]
				if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || keys[key.Value] {
					return nil, errs.Invalidf("Clash subscription YAML is invalid")
				}
				keys[key.Value] = true
			}
		case yaml.SequenceNode:
			if node.Tag != "!!seq" {
				return nil, errs.Invalidf("Clash subscription YAML is invalid")
			}
		case yaml.ScalarNode:
			switch node.Tag {
			case "!!str", "!!int", "!!float", "!!bool", "!!null":
			default:
				return nil, errs.Invalidf("Clash subscription YAML is invalid")
			}
		default:
			return nil, errs.Invalidf("Clash subscription YAML is invalid")
		}
		for _, child := range node.Content {
			pending = append(pending, item{child, entry.depth + 1})
		}
	}
	var value any
	if err := root.Decode(&value); err != nil {
		return nil, errs.Invalidf("Clash subscription YAML is invalid")
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, errs.Invalidf("Clash subscription YAML is invalid")
	}
	return json.RawMessage(out.Bytes()), nil
}

func ParseDocument(source string) (Preview, error) {
	var decoded json.RawMessage
	source = strings.TrimSpace(source)
	if !json.Valid([]byte(source)) && clashDocument.MatchString(source) {
		var err error
		decoded, err = DecodeYAML(source)
		if err != nil {
			return Preview{}, err
		}
	}
	return ParseSubscription(source, decoded)
}

func init() {
	Commands["subscription-decode-yaml"] = func(raw json.RawMessage) (any, error) {
		var req struct{ Text string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return DecodeYAML(req.Text)
	}
	Commands["subscription-parse-document"] = func(raw json.RawMessage) (any, error) {
		var req struct{ Text string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return ParseDocument(req.Text)
	}
}

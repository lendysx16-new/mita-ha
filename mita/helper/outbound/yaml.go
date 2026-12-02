package outbound

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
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
	value, err := yamlValue(&root, 0)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, errs.Invalidf("Clash subscription YAML is invalid")
	}
	return json.RawMessage(out.Bytes()), nil
}

func yamlValue(node *yaml.Node, depth int) (any, error) {
	if depth > 64 {
		return nil, errs.Invalidf("Clash subscription YAML is too complex")
	}
	if node.Kind == yaml.AliasNode || node.Anchor != "" || node.Tag == "!!merge" {
		return nil, errs.Invalidf("Clash subscription cannot use YAML aliases")
	}
	if node.Kind != yaml.DocumentNode && !strings.HasPrefix(node.ShortTag(), "!!") {
		return nil, errs.Invalidf("Clash subscription YAML is invalid")
	}
	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) == 0 {
			return nil, nil
		}
		return yamlValue(node.Content[0], depth+1)
	case yaml.MappingNode:
		result := map[string]any{}
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind == yaml.AliasNode || key.Anchor != "" || key.Tag == "!!merge" {
				return nil, errs.Invalidf("Clash subscription cannot use YAML aliases")
			}
			if key.Kind != yaml.ScalarNode {
				return nil, errs.Invalidf("Clash subscription YAML is invalid")
			}
			item, err := yamlValue(node.Content[i+1], depth+1)
			if err != nil {
				return nil, err
			}
			result[key.Value] = item
		}
		return result, nil
	case yaml.SequenceNode:
		result := make([]any, 0, len(node.Content))
		for _, child := range node.Content {
			item, err := yamlValue(child, depth+1)
			if err != nil {
				return nil, err
			}
			result = append(result, item)
		}
		return result, nil
	case yaml.ScalarNode:
		switch node.ShortTag() {
		case "!!str", "!!int", "!!bool", "!!null":
			var value any
			if err := node.Decode(&value); err != nil {
				return nil, errs.Invalidf("Clash subscription YAML is invalid")
			}
			return value, nil
		case "!!float":
			var value float64
			if err := node.Decode(&value); err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
				return node.Value, nil
			}
			return value, nil
		}
		return node.Value, nil
	}
	return nil, errs.Invalidf("Clash subscription YAML is invalid")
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

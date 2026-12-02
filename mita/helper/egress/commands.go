package egress

import "encoding/json"

type policiesRequest struct {
	Egress        json.RawMessage `json:"egress"`
	OutboundNames []string        `json:"outbound_names"`
}

type valueRequest struct {
	Value         json.RawMessage `json:"value"`
	Egress        json.RawMessage `json:"egress"`
	OutboundNames []string        `json:"outbound_names"`
}

var Commands = map[string]func(json.RawMessage) (any, error){
	"egress-normalize": func(raw json.RawMessage) (any, error) {
		var req valueRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Normalize(req.Egress, RuleDestinationLimit, req.OutboundNames)
	},
	"egress-final": func(raw json.RawMessage) (any, error) {
		var req valueRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return NormalizeFinal(req.Value, req.OutboundNames)
	},
	"egress-policies": func(raw json.RawMessage) (any, error) {
		var req policiesRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		rules, err := Policies(req.Egress, req.OutboundNames)
		if err != nil {
			return nil, err
		}
		if rules == nil {
			rules = []Rule{}
		}
		return rules, nil
	},
}

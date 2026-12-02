package settings

import "encoding/json"

type valueRequest struct {
	Value json.RawMessage `json:"value"`
}

func valueCommand(run func(json.RawMessage) (string, error)) func(json.RawMessage) (any, error) {
	return func(raw json.RawMessage) (any, error) {
		var req valueRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return run(req.Value)
	}
}

var Commands = map[string]func(json.RawMessage) (any, error){
	"settings-update": func(raw json.RawMessage) (any, error) {
		var req UpdateRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return Update(req)
	},
	"base-url":      valueCommand(NormalizeBaseURL),
	"contact-email": valueCommand(NormalizeContactEmail),
}

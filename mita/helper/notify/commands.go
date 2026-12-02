package notify

import "encoding/json"

type request struct {
	Settings json.RawMessage `json:"settings"`
	ChatIDs  json.RawMessage `json:"chat_ids"`
	Message  string          `json:"message"`
	Require  bool            `json:"require"`
	Outbound *outbound       `json:"outbound"`
}

type outbound struct {
	Port     int    `json:"port"`
	Password string `json:"password"`
}

func handler(run func(request) (any, error)) func(json.RawMessage) (any, error) {
	return func(raw json.RawMessage) (any, error) {
		var req request
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return run(req)
	}
}

var Commands = map[string]func(json.RawMessage) (any, error){
	"telegram-normalize": handler(func(req request) (any, error) { return normalizeChatIDs(req.ChatIDs) }),
	"telegram-validate": handler(func(req request) (any, error) {
		settings, err := decodeTelegram(req.Settings)
		if err != nil {
			return nil, err
		}
		return nil, settings.validate(req.Require)
	}),
	"telegram-send": handler(func(req request) (any, error) {
		settings, err := decodeTelegram(req.Settings)
		if err != nil {
			return nil, err
		}
		return nil, sendTelegram(settings, req.Message, req.Outbound)
	}),
	"smtp-validate": handler(func(req request) (any, error) {
		settings, err := decodeSMTP(req.Settings)
		if err != nil {
			return nil, err
		}
		return nil, settings.validate(req.Require)
	}),
	"smtp-send": handler(func(req request) (any, error) {
		settings, err := decodeSMTP(req.Settings)
		if err != nil {
			return nil, err
		}
		return nil, sendSMTP(settings, req.Message)
	}),
}

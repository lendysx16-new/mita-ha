package cli

import (
	"encoding/json"
	"io"

	"github.com/enfein/mieru/v3/pkg/appctl/appctlpb"
)

func writeConnectionIPs(info *appctlpb.SessionInfoList, w io.Writer) error {
	result := make(map[string][]string)
	for _, session := range info.GetItems() {
		if session.GetUserName() != "" && session.GetState() == "ESTABLISHED" {
			result[session.GetUserName()] = append(result[session.GetUserName()], session.GetRemoteAddr())
		}
	}
	return json.NewEncoder(w).Encode(result)
}

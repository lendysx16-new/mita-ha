package connections

import "strings"

type PortConflict struct {
	Protocol string `json:"protocol"`
	Network  string `json:"network"`
	Port     int    `json:"port"`
	Message  string `json:"message"`
}

type PortConflicts []PortConflict

func (c PortConflicts) Error() string {
	messages := make([]string, len(c))
	for i, conflict := range c {
		messages[i] = conflict.Message
	}
	return strings.Join(messages, " ")
}

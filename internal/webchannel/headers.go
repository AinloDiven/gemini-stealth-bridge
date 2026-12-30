// Package webchannel implements the Google WebChannel (v1/processSession)
// transport over transport.StealthClient.
package webchannel

import (
	"encoding/json"
	"os"
)

// IdentityHeaders carries the page-level identity headers embedded inside the
// WebChannel handshake's $httpHeaders query parameter.
type IdentityHeaders struct {
	AuthUser    string
	APIKey      string // WIZ_global_data.d2zJAe
	ServerToken string // WIZ_global_data.PI9WOb
	Extra       [][2]string
}

type headerBlockFile struct {
	Headers [][2]string `json:"headers"`
}

// LoadHeaderBlock reads extra $httpHeaders entries from a JSON fixture file.
func LoadHeaderBlock(path string) ([][2]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f headerBlockFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	return f.Headers, nil
}

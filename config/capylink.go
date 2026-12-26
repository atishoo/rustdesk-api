package config

import (
	"encoding/base64"
	"fmt"
)

const (
	DefaultIdServerPort    = 21116
	DefaultRelayServerPort = 21117
)

type Capylink struct {
	IdServer        string `mapstructure:"id-server"`
	IdServerPort    int    `mapstructure:"-"`
	RelayServer     string `mapstructure:"relay-server"`
	RelayServerPort int    `mapstructure:"-"`
	ApiServer       string `mapstructure:"api-server"`
	Key             string `mapstructure:"key"`
	//webclient-magic-queryonline
	WebclientMagicQueryonline int    `mapstructure:"webclient-magic-queryonline"`
	WebclientShareApiServer   string `mapstructure:"webclient-share-api-server"`
	WsHost                    string `mapstructure:"ws-host"`
	DeviceCredentialKey       string `mapstructure:"device-credential-key"`
}

func (rd *Capylink) DeviceCredentialKeyBytes() ([]byte, error) {
	if rd.DeviceCredentialKey == "" {
		return nil, nil
	}
	key, err := base64.StdEncoding.Strict().DecodeString(rd.DeviceCredentialKey)
	if err != nil || len(key) != 32 || base64.StdEncoding.EncodeToString(key) != rd.DeviceCredentialKey {
		return nil, fmt.Errorf("capylink.device-credential-key must be a standard Base64-encoded 32-byte key")
	}
	return key, nil
}

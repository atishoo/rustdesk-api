package config

import (
	"crypto/ed25519"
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

	ComputerUseDevices []ComputerUseDevice `mapstructure:"computer-use-devices"`
}

type ComputerUseDevice struct {
	ID        string `mapstructure:"device-id"`
	UUID      string `mapstructure:"device-uuid"`
	OwnerID   uint   `mapstructure:"owner-id"`
	PublicKey string `mapstructure:"public-key"`
}

func (rd *Capylink) ValidateComputerUseDevices() error {
	seen := make(map[[2]string]bool, len(rd.ComputerUseDevices))
	for i, device := range rd.ComputerUseDevices {
		key, err := base64.StdEncoding.Strict().DecodeString(device.PublicKey)
		identity := [2]string{device.ID, device.UUID}
		if device.ID == "" || len(device.ID) > 256 || device.UUID == "" || len(device.UUID) > 256 ||
			device.OwnerID == 0 || err != nil || len(key) != ed25519.PublicKeySize || seen[identity] {
			return fmt.Errorf("invalid capylink.computer-use-devices entry %d", i+1)
		}
		seen[identity] = true
	}
	return nil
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

package api

import (
	"encoding/json"

	"github.com/lejianwen/rustdesk-api/v2/model"
)

type AddressBookFormData struct {
	Tags      []string                  `json:"tags"`
	Peers     []addressBookSnapshotPeer `json:"peers"`
	TagColors string                    `json:"tag_colors"`
}

// The GET snapshot carries server timestamps, which the upload leaves untouched.
type addressBookSnapshotPeer struct {
	*model.AddressBook
	CreatedAt json.RawMessage `json:"created_at"`
	UpdatedAt json.RawMessage `json:"updated_at"`
}

type AddressBookForm struct {
	Data string `json:"data" example:"{\"tags\":[\"tag1\",\"tag2\",\"tag3\"],\"peers\":[{\"id\":\"abc\",\"username\":\"abv-l\",\"hostname\":\"\",\"platform\":\"Windows\",\"alias\":\"\",\"tags\":[\"tag1\",\"tag2\"],\"hash\":\"hash\"}],\"tag_colors\":\"{\\\"tag1\\\":4288585374,\\\"tag2\\\":4278238420,\\\"tag3\\\":4291681337}\"}"`
}

type PeerForm struct {
	Cpu      string               `json:"cpu"`
	Hostname string               `json:"hostname"`
	Id       model.DeviceIdentity `json:"id"`
	Memory   string               `json:"memory"`
	Os       string               `json:"os"`
	Username string               `json:"username"`
	Uuid     model.DeviceIdentity `json:"uuid"`
	Version  string               `json:"version"`
}

type PeerListQuery struct {
	Page     uint `form:"page"`
	Current  uint `form:"current"`
	PageSize uint `form:"pageSize"`
}

type PeerAliasForm struct {
	RowId uint    `json:"row_id"`
	Alias *string `json:"alias"`
}

func (pf *PeerForm) ToPeer() *model.Peer {
	return &model.Peer{
		Cpu:      pf.Cpu,
		Hostname: pf.Hostname,
		Id:       pf.Id,
		Memory:   pf.Memory,
		Os:       pf.Os,
		Username: pf.Username,
		Uuid:     pf.Uuid,
		Version:  pf.Version,
	}
}

// PersonalAddressBookForm 个人地址簿表单
type PersonalAddressBookForm struct {
	model.AddressBook
	ForceAlwaysRelay string `json:"forceAlwaysRelay"`
}

func (pabf *PersonalAddressBookForm) ToAddressBook() *model.AddressBook {
	return &model.AddressBook{
		RowId:            pabf.RowId,
		Id:               pabf.Id,
		Username:         pabf.Username,
		Hostname:         pabf.Hostname,
		Alias:            pabf.Alias,
		Note:             pabf.Note,
		Platform:         pabf.Platform,
		Tags:             pabf.Tags,
		Hash:             pabf.Hash,
		UserId:           pabf.UserId,
		ForceAlwaysRelay: pabf.ForceAlwaysRelay == "true",
		RdpPort:          pabf.RdpPort,
		RdpUsername:      pabf.RdpUsername,
		Online:           pabf.Online,
		SameServer:       pabf.SameServer,
	}
}

type TagRenameForm struct {
	Old string `json:"old"`
	New string `json:"new"`
}
type TagColorForm struct {
	Name  string `json:"name"`
	Color uint   `json:"color"`
}

type PeerInfoInHeartbeat struct {
	Id   model.DeviceIdentity `json:"id"`
	Uuid model.DeviceIdentity `json:"uuid"`
	Ver  int                  `json:"ver"`
}

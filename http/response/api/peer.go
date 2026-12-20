package api

import "github.com/lejianwen/rustdesk-api/v2/model"

type PeerPayload struct {
	Id           string          `json:"id"`
	RowId        uint            `json:"row_id"`
	Alias        string          `json:"alias"`
	CanEditAlias bool            `json:"can_edit_alias"`
	Info         PeerPayloadInfo `json:"info"`
}

type PeerPayloadInfo struct {
	DeviceName string `json:"device_name"`
	Os         string `json:"os"`
	Username   string `json:"username"`
}

func (pp *PeerPayload) FromPeer(p *model.Peer) {
	pp.Id = string(p.Id)
	pp.RowId = p.RowId
	pp.CanEditAlias = true
	if p.Alias != nil {
		pp.Alias = *p.Alias
	}
	pp.Info = PeerPayloadInfo{
		DeviceName: p.Hostname,
		Os:         p.Os,
		Username:   p.Username,
	}
}

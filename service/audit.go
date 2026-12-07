package service

import (
	"cmp"
	"context"
	"slices"

	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/gorm"
)

type AuditService struct {
}

func (as *AuditService) AuditConnList(page, pageSize uint, where func(tx *gorm.DB)) (res *model.AuditConnList) {
	res = &model.AuditConnList{}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.AuditConn{})
	if where != nil {
		where(tx)
	}
	tx.Count(&res.Total)
	tx.Scopes(Paginate(page, pageSize))
	tx.Find(&res.AuditConns)
	return
}

// Create 创建
func (as *AuditService) CreateAuditConn(u *model.AuditConn) error {
	res := DB.Create(u).Error
	return res
}
func (as *AuditService) DeleteAuditConn(u *model.AuditConn) error {
	return DB.Delete(u).Error
}

// Update 更新
func (as *AuditService) UpdateAuditConn(u *model.AuditConn) error {
	return DB.Model(u).Updates(u).Error
}

// InfoByPeerIdAndConnId
func (as *AuditService) InfoByPeerIdAndConnId(peerId string, connId int64) (res *model.AuditConn) {
	res = &model.AuditConn{}
	DB.Where("peer_id = ? and conn_id = ?", peerId, connId).First(res)
	return
}

// ConnInfoById
func (as *AuditService) ConnInfoById(id uint) (res *model.AuditConn) {
	res = &model.AuditConn{}
	DB.Where("id = ?", id).First(res)
	return
}

// FileInfoById
func (as *AuditService) FileInfoById(id uint) (res *model.AuditFile) {
	res = &model.AuditFile{}
	DB.Where("id = ?", id).First(res)
	return
}

func (as *AuditService) AuditFileList(ctx context.Context, page, pageSize uint, where func(tx *gorm.DB)) (*model.AuditFileList, error) {
	res := &model.AuditFileList{}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	db := DB.WithContext(ctx)
	tx := db.Model(&model.AuditFile{})
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return nil, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.AuditFiles).Error; err != nil {
		return nil, err
	}
	peers, err := auditFilePeers(db, res.AuditFiles)
	if err != nil {
		return nil, err
	}
	for _, file := range res.AuditFiles {
		if peer := peers[auditFilePeer{model.DeviceIdentity(file.PeerId), model.DeviceIdentity(file.Uuid)}]; peer != nil {
			file.PeerName = cmp.Or(peer.Hostname, peer.Username)
			if peer.Alias != nil {
				file.PeerAlias = *peer.Alias
			}
		}
		if peer := peers[auditFilePeer{id: model.DeviceIdentity(file.FromPeer)}]; peer != nil {
			file.FromDeviceName = cmp.Or(peer.Hostname, peer.Username)
			if peer.Alias != nil {
				file.FromAlias = *peer.Alias
			}
		}
	}
	return res, nil
}

type auditFilePeer struct {
	id   model.DeviceIdentity
	uuid model.DeviceIdentity
}

func auditFilePeers(db *gorm.DB, files []*model.AuditFile) (map[auditFilePeer]*model.Peer, error) {
	peers := make(map[auditFilePeer]*model.Peer)
	for _, file := range files {
		peers[auditFilePeer{model.DeviceIdentity(file.PeerId), model.DeviceIdentity(file.Uuid)}] = nil
		peers[auditFilePeer{id: model.DeviceIdentity(file.FromPeer)}] = nil
	}
	var exact [][]any
	var bare []model.DeviceIdentity
	for identity := range peers {
		if identity.id == "" {
			continue
		}
		if identity.uuid == "" {
			bare = append(bare, identity.id)
		} else {
			exact = append(exact, []any{identity.id, identity.uuid})
		}
	}
	query := db.Model(&model.Peer{}).Select("id", "uuid", "hostname", "username", "alias").Session(&gorm.Session{})
	for batch := range slices.Chunk(exact, 400) {
		var matches []*model.Peer
		if err := query.Where("(id, uuid) IN ?", batch).Find(&matches).Error; err != nil {
			return nil, err
		}
		for _, peer := range matches {
			peers[auditFilePeer{peer.Id, peer.Uuid}] = peer
		}
	}
	for batch := range slices.Chunk(bare, 400) {
		var matches []*model.Peer
		if err := uniquePeerIDs(query.Where("id IN ?", batch)).Find(&matches).Error; err != nil {
			return nil, err
		}
		for _, peer := range matches {
			peers[auditFilePeer{id: peer.Id}] = peer
		}
	}
	return peers, nil
}

// CreateAuditFile
func (as *AuditService) CreateAuditFile(u *model.AuditFile) error {
	res := DB.Create(u).Error
	return res
}
func (as *AuditService) DeleteAuditFile(u *model.AuditFile) error {
	return DB.Delete(u).Error
}

// Update 更新
func (as *AuditService) UpdateAuditFile(u *model.AuditFile) error {
	return DB.Model(u).Updates(u).Error
}

func (as *AuditService) BatchDeleteAuditConn(ids []uint) error {
	return DB.Where("id in (?)", ids).Delete(&model.AuditConn{}).Error
}

func (as *AuditService) BatchDeleteAuditFile(ids []uint) error {
	return DB.Where("id in (?)", ids).Delete(&model.AuditFile{}).Error
}

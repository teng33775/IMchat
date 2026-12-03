package model

import (
	"time"

	"gorm.io/gorm"
)

type User struct {
	ID        uint           `gorm:"primaryKey"              json:"id"`
	Username  string         `gorm:"uniqueIndex;not          null;size:50" json:"username"`
	Email     string         `gorm:"uniqueIndex;not          null;size:100" json:"email"`
	Password  string         `gorm:"not                      null;size:255" json:"-"`
	Nickname  string         `gorm:"size:50"                 json:"nickname"`
	Avatar    string         `gorm:"size:255"                json:"avatar"`
	Status    string         `gorm:"default:offline;size:20" json:"status"`
	LastSeen  *time.Time     `json:"last_seen,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}

type Room struct {
	ID          uint      `gorm:"primaryKey"             json:"id"`
	Name        string    `gorm:"not                     null;size:100" json:"name"`
	Description string    `gorm:"size:255"               json:"description"`
	Type        string    `gorm:"default:public;size:20" json:"type"`
	Avatar      string    `gorm:"size:255"               json:"avatar"`
	CreatedBy   uint      `gorm:"not                     null;index" json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	Creator     *User     `gorm:"foreignKey:CreatedBy" json:"-"`
}

type RoomMember struct {
	ID       uint      `gorm:"primaryKey"             json:"id"`
	RoomID   uint      `gorm:"not                     null;uniqueIndex:uq_room_user" json:"room_id"`
	UserID   uint      `gorm:"not                     null;uniqueIndex:uq_room_user;index" json:"user_id"`
	Role     string    `gorm:"default:member;size:20" json:"role"`
	JoinedAt time.Time `gorm:"autoCreateTime" json:"joined_at"`
	Room     *Room     `json:"-"`
	User     *User     `json:"-"`
}

const MessageTypeRoomLeave = "room_leave"

type Message struct {
	ID              uint          `gorm:"primaryKey"           json:"id"`
	Content         string        `gorm:"type:text;not         null" json:"content"`
	Type            string        `gorm:"default:text;size:20" json:"type"`
	Status          string        `gorm:"default:sent;size:20" json:"status"`
	CreatedAt       time.Time     `gorm:"index" json:"created_at"`
	SenderID        uint          `gorm:"not null;index;uniqueIndex:uq_message_client,priority:1" json:"sender_id"`
	ClientMessageID *string       `gorm:"size:64;uniqueIndex:uq_message_client,priority:2" json:"client_msg_id,omitempty"`
	ReceiverID      *uint         `gorm:"index" json:"receiver_id,omitempty"`
	RoomID          *uint         `gorm:"index" json:"room_id,omitempty"`
	AttachmentID    *uint         `gorm:"uniqueIndex" json:"attachment_id,omitempty"`
	Attachment      *Attachment   `json:"attachment,omitempty"`
	ReplyToID       *uint         `json:"reply_to_id,omitempty"`
	ReplyAtMS       *int          `json:"reply_at_ms,omitempty"`
	Quote           *MessageQuote `gorm:"serializer:json;type:text" json:"quote,omitempty"`
	Sender          *User         `json:"-"`
	Receiver        *User         `json:"-"`
	Room            *Room         `json:"-"`
}

type MessageQuote struct {
	ID       uint   `json:"id"`
	SenderID uint   `json:"sender_id"`
	Type     string `json:"type"`
	Excerpt  string `json:"excerpt,omitempty"`
}

type Attachment struct {
	ID         uint       `gorm:"primaryKey" json:"id"`
	OwnerID    uint       `gorm:"not null;uniqueIndex:uq_attachment_owner_key" json:"-"`
	UploadKey  string     `gorm:"not null;size:64;uniqueIndex:uq_attachment_owner_key" json:"-"`
	Kind       string     `gorm:"not null;size:10" json:"kind"`
	MIME       string     `gorm:"not null;size:64" json:"mime"`
	Size       int        `gorm:"not null" json:"size"`
	DurationMS int        `json:"duration_ms,omitempty"`
	Digest     string     `gorm:"not null;size:64" json:"-"`
	CreatedAt  time.Time  `gorm:"index:idx_unused_attachment,priority:2" json:"-"`
	UsedAt     *time.Time `gorm:"index:idx_unused_attachment,priority:1" json:"-"`
}

type AttachmentBlob struct {
	AttachmentID uint   `gorm:"primaryKey;autoIncrement:false"`
	Data         []byte `gorm:"type:longblob;not null"`
	Thumbnail    []byte `gorm:"type:mediumblob"`
}

type DeliveryRecipient struct {
	UserID         uint `json:"user_id"`
	NotificationID uint `json:"notification_id"`
}

type MessageDelivery struct {
	Message    Message             `json:"message"`
	Recipients []DeliveryRecipient `json:"recipients"`
}

type DeliveryOutbox struct {
	MessageID    uint    `gorm:"primaryKey;autoIncrement:false"`
	Sequence     *uint64 `gorm:"uniqueIndex"`
	Payload      []byte  `gorm:"type:longblob;not null"`
	DispatchedAt *time.Time
}

type DeliverySequence struct {
	ID   uint8 `gorm:"primaryKey;autoIncrement:false"`
	Last uint64
}

type UserSession struct {
	ID        uint      `gorm:"primaryKey"     json:"id"`
	UserID    uint      `gorm:"not             null;index" json:"user_id"`
	Token     string    `gorm:"uniqueIndex;not null;size:64" json:"-"`
	IP        string    `gorm:"size:45"        json:"ip"`
	UserAgent string    `gorm:"size:255"       json:"user_agent"`
	ExpiresAt time.Time `gorm:"not null;index" json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
	User      *User     `json:"-"`
}

type Notification struct {
	ID          uint       `gorm:"primaryKey"  json:"id"`
	UserID      uint       `gorm:"not          null;uniqueIndex:uq_notification;index:idx_user_read" json:"user_id"`
	MessageID   uint       `gorm:"not          null;uniqueIndex:uq_notification;index" json:"message_id"`
	Type        string     `gorm:"size:20;not  null" json:"type"`
	Title       string     `gorm:"size:100;not null" json:"title"`
	ReadAt      *time.Time `gorm:"index:idx_user_read" json:"read_at,omitempty"`
	DeliveredAt *time.Time `json:"delivered_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	User        *User      `json:"-"`
	Message     *Message   `json:"data,omitempty"`
}

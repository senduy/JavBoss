package jellyfin

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
)

const (
	KindUser          byte = 1
	KindView          byte = 2
	KindFavoriteGroup byte = 3
	KindPreset        byte = 4
	KindDirectory     byte = 5
	KindJav           byte = 16
	KindLocation      byte = 17
	KindIdol          byte = 32
	KindTag           byte = 33
	KindStudio        byte = 34
	KindVRIdol        byte = 35

	ViewAllJav    int64 = 1
	ViewAllVideos int64 = 2
	ViewVRJav     int64 = 3
	ViewVRVideos  int64 = 4
	ViewVRIdols   int64 = 5
	ViewAllIdols  int64 = 6
)

var idMagic = [4]byte{'j', 'b', 'j', 'f'}

// IDCodec reversibly maps (kind, numericID) pairs to unguessable 32-char hex GUIDs.
type IDCodec struct {
	block cipher.Block
}

// NewIDCodec creates a codec derived from the server's persisted secret.
func NewIDCodec(secret []byte) (*IDCodec, error) {
	if len(secret) == 0 {
		return nil, fmt.Errorf("create jellyfin id codec: empty secret")
	}
	input := make([]byte, 0, len("javboss-jellyfin-id:")+len(secret))
	input = append(input, "javboss-jellyfin-id:"...)
	input = append(input, secret...)
	sum := sha256.Sum256(input)
	block, err := aes.NewCipher(sum[:16])
	if err != nil {
		return nil, fmt.Errorf("create jellyfin id cipher: %w", err)
	}
	return &IDCodec{block: block}, nil
}

// Encode turns a typed positive numeric ID into a 32-character lowercase hex GUID.
func (codec *IDCodec) Encode(kind byte, id int64) string {
	if id <= 0 {
		return ""
	}
	var plain [16]byte
	copy(plain[:4], idMagic[:])
	plain[4] = kind
	binary.BigEndian.PutUint64(plain[8:], uint64(id))
	var encrypted [16]byte
	codec.block.Encrypt(encrypted[:], plain[:])
	return hex.EncodeToString(encrypted[:])
}

// Decode recovers (kind, id) from a GUID, accepting optional UUID hyphens and uppercase hex.
func (codec *IDCodec) Decode(raw string) (byte, int64, bool) {
	cleaned := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(raw), "-", ""))
	if len(cleaned) != 32 {
		return 0, 0, false
	}
	var encrypted [16]byte
	if _, err := hex.Decode(encrypted[:], []byte(cleaned)); err != nil {
		return 0, 0, false
	}
	var plain [16]byte
	codec.block.Decrypt(plain[:], encrypted[:])
	if plain[0] != idMagic[0] || plain[1] != idMagic[1] || plain[2] != idMagic[2] || plain[3] != idMagic[3] {
		return 0, 0, false
	}
	if plain[5] != 0 || plain[6] != 0 || plain[7] != 0 {
		return 0, 0, false
	}
	val := binary.BigEndian.Uint64(plain[8:])
	if val == 0 || val > uint64(^uint64(0)>>1) {
		return 0, 0, false
	}
	return plain[4], int64(val), true
}

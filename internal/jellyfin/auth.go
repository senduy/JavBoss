package jellyfin

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"javboss/internal/db"
)

const (
	DefaultUsername      = "admin"
	DefaultPort          = 8096
	ConfigKeyEnabled     = "jellyfin_enabled"
	ConfigKeyPort        = "jellyfin_port"
	ConfigKeyServerID    = "jellyfin_server_id"
	ConfigKeyTokenSecret = "jellyfin_token_secret"
)

var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrLoginLocked        = errors.New("login temporarily locked")
)

// AuthVerifier validates credentials without creating web session cookies.
type AuthVerifier interface {
	VerifyPassword(client, password string) (sessionVersion uint64, retryAfter time.Duration, err error)
	SessionVersion() uint64
}

// PublicConfig strips internal Jellyfin secrets and normalizes public defaults.
func PublicConfig(cfg map[string]string) {
	if cfg == nil {
		return
	}
	delete(cfg, ConfigKeyTokenSecret)
	cfg[ConfigKeyEnabled] = strconv.FormatBool(ParseEnabled(cfg[ConfigKeyEnabled]))
	cfg[ConfigKeyPort] = strconv.Itoa(ParsePort(cfg[ConfigKeyPort]))
}

// EnsureServerSecrets loads or generates the persistent server ID and token secret.
func EnsureServerSecrets(ctx context.Context, store *db.Store) (string, []byte, error) {
	cfg, err := store.ListConfig(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("load jellyfin secrets: %w", err)
	}
	serverID := strings.ToLower(strings.TrimSpace(cfg[ConfigKeyServerID]))
	rawSecret := strings.ToLower(strings.TrimSpace(cfg[ConfigKeyTokenSecret]))
	updates := make(map[string]string)

	if len(serverID) != 32 || !isValidHex(serverID) {
		var buf [16]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return "", nil, fmt.Errorf("generate jellyfin server id: %w", err)
		}
		serverID = hex.EncodeToString(buf[:])
		updates[ConfigKeyServerID] = serverID
	}

	var secret []byte
	if len(rawSecret) == 64 {
		decoded, err := hex.DecodeString(rawSecret)
		if err == nil && len(decoded) == 32 {
			secret = decoded
		}
	}
	if len(secret) != 32 {
		secret = make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return "", nil, fmt.Errorf("generate jellyfin token secret: %w", err)
		}
		updates[ConfigKeyTokenSecret] = hex.EncodeToString(secret)
	}

	if len(updates) > 0 {
		if err := store.UpsertConfig(ctx, updates); err != nil {
			return "", nil, fmt.Errorf("save jellyfin secrets: %w", err)
		}
	}
	return serverID, secret, nil
}

func isValidHex(value string) bool {
	_, err := hex.DecodeString(value)
	return err == nil
}

// TokenSigner signs and validates stateless Jellyfin access tokens bound to sessionVersion.
type TokenSigner struct {
	secret []byte
}

func NewTokenSigner(secret []byte) (*TokenSigner, error) {
	if len(secret) == 0 {
		return nil, fmt.Errorf("create jellyfin token signer: empty secret")
	}
	key := make([]byte, len(secret))
	copy(key, secret)
	return &TokenSigner{secret: key}, nil
}

// Issue creates a signed token invalidated automatically when sessionVersion changes.
func (signer *TokenSigner) Issue(sessionVersion uint64) (string, error) {
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", fmt.Errorf("generate jellyfin token nonce: %w", err)
	}
	payload := fmt.Sprintf("jf1.%d.%s", sessionVersion, hex.EncodeToString(nonce[:]))
	sig := signer.sign(payload)
	return payload + "." + sig, nil
}

// Verify checks token format, HMAC signature, and session version.
func (signer *TokenSigner) Verify(token string, expectedSessionVersion uint64) bool {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 4 || parts[0] != "jf1" || parts[2] == "" || len(parts[3]) != 32 {
		return false
	}
	payload := parts[0] + "." + parts[1] + "." + parts[2]
	expectedSig := signer.sign(payload)
	if !hmac.Equal([]byte(parts[3]), []byte(expectedSig)) {
		return false
	}
	version, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		return false
	}
	return version == expectedSessionVersion
}

func (signer *TokenSigner) sign(payload string) string {
	mac := hmac.New(sha256.New, signer.secret)
	mac.Write([]byte(payload))
	sum := mac.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

// ClientAuth holds parsed Jellyfin/Emby client metadata and token.
type ClientAuth struct {
	Client   string
	Device   string
	DeviceID string
	Version  string
	Token    string
}

// ExtractClientAuth reads MediaBrowser/Emby auth headers, token headers, and query parameters.
func ExtractClientAuth(req *http.Request) ClientAuth {
	var auth ClientAuth
	for _, headerName := range []string{"X-Emby-Authorization", "Authorization"} {
		headerVal := strings.TrimSpace(req.Header.Get(headerName))
		if headerVal == "" {
			continue
		}
		parseMediaBrowserHeader(headerVal, &auth)
	}
	if auth.Token == "" {
		for _, headerName := range []string{"X-Emby-Token", "X-MediaBrowser-Token"} {
			if value := strings.TrimSpace(req.Header.Get(headerName)); value != "" {
				auth.Token = value
				break
			}
		}
	}
	if auth.Token == "" {
		for key, values := range req.URL.Query() {
			switch strings.ToLower(key) {
			case "api_key", "apikey", "x-emby-token":
				for _, value := range values {
					if trimmed := strings.TrimSpace(value); trimmed != "" {
						auth.Token = trimmed
						break
					}
				}
			}
			if auth.Token != "" {
				break
			}
		}
	}
	return auth
}

func parseMediaBrowserHeader(raw string, auth *ClientAuth) {
	lower := strings.ToLower(raw)
	switch {
	case strings.HasPrefix(lower, "mediabrowser "):
		raw = raw[len("mediabrowser "):]
	case strings.HasPrefix(lower, "emby "):
		raw = raw[len("emby "):]
	default:
		return
	}
	for _, part := range splitAuthPairs(raw) {
		key, val, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = strings.TrimSpace(val)
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			val = val[1 : len(val)-1]
		}
		if unescaped, err := url.QueryUnescape(val); err == nil {
			val = unescaped
		}
		switch key {
		case "client":
			if auth.Client == "" {
				auth.Client = val
			}
		case "device":
			if auth.Device == "" {
				auth.Device = val
			}
		case "deviceid":
			if auth.DeviceID == "" {
				auth.DeviceID = val
			}
		case "version":
			if auth.Version == "" {
				auth.Version = val
			}
		case "token":
			if auth.Token == "" {
				auth.Token = val
			}
		}
	}
}

func splitAuthPairs(raw string) []string {
	var parts []string
	var buf strings.Builder
	inQuotes := false
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if ch == '"' && (i == 0 || raw[i-1] != '\\') {
			inQuotes = !inQuotes
			buf.WriteByte(ch)
			continue
		}
		if ch == ',' && !inQuotes {
			if part := strings.TrimSpace(buf.String()); part != "" {
				parts = append(parts, part)
			}
			buf.Reset()
			continue
		}
		buf.WriteByte(ch)
	}
	if part := strings.TrimSpace(buf.String()); part != "" {
		parts = append(parts, part)
	}
	return parts
}

package bridge

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Ciphers supported by Laravel PHP's Illuminate\Encryption\Encrypter.
const (
	AES128CBC = "aes-128-cbc"
	AES256CBC = "aes-256-cbc"
	AES128GCM = "aes-128-gcm"
	AES256GCM = "aes-256-gcm"
)

var (
	// ErrInvalidPayload means the value is not a Laravel encrypted payload.
	ErrInvalidPayload = errors.New("bridge: invalid encrypted payload")
	// ErrInvalidMAC means no configured key produced a valid MAC or tag.
	ErrInvalidMAC = errors.New("bridge: invalid MAC")
)

// Encrypter decrypts (and encrypts) values exactly like Laravel PHP's
// Illuminate\Encryption\Encrypter, including key rotation through
// APP_PREVIOUS_KEYS. It never unserializes PHP objects.
type Encrypter struct {
	cipher string
	keys   [][]byte // current key first, then previous keys
}

type payload struct {
	IV    string `json:"iv"`
	Value string `json:"value"`
	MAC   string `json:"mac"`
	Tag   string `json:"tag"`
}

// NewEncrypter builds an Encrypter from APP_KEY, APP_PREVIOUS_KEYS (may be
// empty) and the app cipher (config('app.cipher'), "aes-256-cbc" by default
// in new Laravel apps). Keys may carry the "base64:" prefix.
func NewEncrypter(appKey string, previousKeys []string, cipherName string) (*Encrypter, error) {
	if cipherName == "" {
		cipherName = AES256CBC
	}
	cipherName = strings.ToLower(cipherName)
	size, ok := map[string]int{AES128CBC: 16, AES256CBC: 32, AES128GCM: 16, AES256GCM: 32}[cipherName]
	if !ok {
		return nil, fmt.Errorf("bridge: unsupported cipher %q", cipherName)
	}
	e := &Encrypter{cipher: cipherName}
	for i, k := range append([]string{appKey}, previousKeys...) {
		k = strings.TrimSpace(k)
		if k == "" && i > 0 {
			continue
		}
		raw := []byte(k)
		if strings.HasPrefix(k, "base64:") {
			var err error
			if raw, err = base64.StdEncoding.DecodeString(strings.TrimPrefix(k, "base64:")); err != nil {
				return nil, fmt.Errorf("bridge: key %d is not valid base64: %w", i, err)
			}
		}
		if len(raw) != size {
			return nil, fmt.Errorf("bridge: key %d has %d bytes, %s needs %d", i, len(raw), cipherName, size)
		}
		e.keys = append(e.keys, raw)
	}
	return e, nil
}

func (e *Encrypter) aead() bool { return strings.HasSuffix(e.cipher, "gcm") }

// Decrypt returns the plaintext of a Laravel payload (encrypt($v, false)).
// For values encrypted with serialization, pass the result to Unserialize.
func (e *Encrypter) Decrypt(value string) ([]byte, error) {
	js, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, ErrInvalidPayload
	}
	var p payload
	if err := json.Unmarshal(js, &p); err != nil || p.IV == "" || p.Value == "" {
		return nil, ErrInvalidPayload
	}
	iv, err := base64.StdEncoding.DecodeString(p.IV)
	if err != nil {
		return nil, ErrInvalidPayload
	}
	ct, err := base64.StdEncoding.DecodeString(p.Value)
	if err != nil || len(ct) == 0 {
		return nil, ErrInvalidPayload
	}
	for _, key := range e.keys {
		if e.aead() {
			tag, err := base64.StdEncoding.DecodeString(p.Tag)
			if err != nil || len(tag) != 16 {
				return nil, ErrInvalidPayload
			}
			block, _ := aes.NewCipher(key)
			gcm, err := cipher.NewGCMWithNonceSize(block, len(iv))
			if err != nil {
				return nil, ErrInvalidPayload
			}
			if plain, err := gcm.Open(nil, iv, append(ct, tag...), nil); err == nil {
				return plain, nil
			}
			continue
		}
		want, err := hex.DecodeString(p.MAC)
		if err != nil || !hmac.Equal(mac(key, p.IV, p.Value), want) {
			continue
		}
		if len(iv) != aes.BlockSize || len(ct)%aes.BlockSize != 0 {
			return nil, ErrInvalidPayload
		}
		block, _ := aes.NewCipher(key)
		plain := make([]byte, len(ct))
		cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ct)
		return unpad(plain)
	}
	return nil, ErrInvalidMAC
}

// Encrypt produces a payload Laravel PHP can decrypt with decrypt($v, false).
// Bridge itself only needs Decrypt; Encrypt exists for tests and tools.
func (e *Encrypter) Encrypt(plain []byte) (string, error) {
	key := e.keys[0]
	block, _ := aes.NewCipher(key)
	var p payload
	if e.aead() {
		iv := make([]byte, 12)
		if _, err := rand.Read(iv); err != nil {
			return "", err
		}
		gcm, _ := cipher.NewGCM(block)
		sealed := gcm.Seal(nil, iv, plain, nil)
		ct, tag := sealed[:len(sealed)-16], sealed[len(sealed)-16:]
		p = payload{IV: base64.StdEncoding.EncodeToString(iv), Value: base64.StdEncoding.EncodeToString(ct), Tag: base64.StdEncoding.EncodeToString(tag)}
	} else {
		iv := make([]byte, aes.BlockSize)
		if _, err := rand.Read(iv); err != nil {
			return "", err
		}
		padded := pad(plain)
		ct := make([]byte, len(padded))
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
		p = payload{IV: base64.StdEncoding.EncodeToString(iv), Value: base64.StdEncoding.EncodeToString(ct)}
		p.MAC = hex.EncodeToString(mac(key, p.IV, p.Value))
	}
	js, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(js), nil
}

func mac(key []byte, iv, value string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(iv + value))
	return h.Sum(nil)
}

func pad(b []byte) []byte {
	n := aes.BlockSize - len(b)%aes.BlockSize
	out := make([]byte, len(b), len(b)+n)
	copy(out, b)
	for range n {
		out = append(out, byte(n))
	}
	return out
}

func unpad(b []byte) ([]byte, error) {
	n := int(b[len(b)-1])
	if n == 0 || n > aes.BlockSize || n > len(b) {
		return nil, ErrInvalidPayload
	}
	for _, c := range b[len(b)-n:] {
		if int(c) != n {
			return nil, ErrInvalidPayload
		}
	}
	return b[:len(b)-n], nil
}

// Package applock 管理 macOS 应用锁状态、独立密码密钥保护、会话加解密与重置流程。
package applock

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/argon2"
)

const (
	envelopeVersion     = 1
	modePlainKey        = "plain_key"
	modePasswordWrapped = "argon2id_aes256gcm"

	dataKeySize   = 32
	saltSize      = 16
	nonceSize     = 12
	cipherVersion = 1

	// DefaultKeychainKey 是应用锁在系统钥匙串中使用的独立条目名。
	DefaultKeychainKey = "app-lock:v1:key-envelope"
)

// KDFParams 定义 Argon2id 派生参数。
type KDFParams struct {
	Time    uint32
	Memory  uint32 // KiB
	Threads uint8
}

// DefaultKDFParams 返回符合 OWASP 建议的 Argon2id 参数。
func DefaultKDFParams() KDFParams {
	return KDFParams{
		Time:    3,
		Memory:  64 * 1024, // 64 MiB
		Threads: 4,
	}
}

func (p KDFParams) valid() bool {
	return p.Time >= 1 && p.Time <= 20 &&
		p.Memory >= 1024 && p.Memory <= 1024*1024 &&
		p.Threads >= 1 && p.Threads <= 16
}

// keyEnvelope 保存在系统钥匙串中，记录数据密钥或其密码保护密文。
type keyEnvelope struct {
	Version    int    `json:"version"`
	Mode       string `json:"mode"`
	Key        string `json:"key,omitempty"`
	Salt       string `json:"salt,omitempty"`
	Time       uint32 `json:"argon2_time,omitempty"`
	Memory     uint32 `json:"argon2_memory,omitempty"`
	Threads    uint8  `json:"argon2_threads,omitempty"`
	Nonce      string `json:"nonce,omitempty"`
	WrappedKey string `json:"wrapped_key,omitempty"`
}

func envelopeAAD() []byte {
	return []byte(fmt.Sprintf("ghostfish:applock:v%d:%s", envelopeVersion, modePasswordWrapped))
}

func randomBytes(n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return nil, fmt.Errorf("生成随机数失败：%w", err)
	}
	return buf, nil
}

func encodePlainEnvelope(dataKey []byte) ([]byte, error) {
	if len(dataKey) != dataKeySize {
		return nil, errors.New("数据密钥长度无效")
	}
	env := keyEnvelope{
		Version: envelopeVersion,
		Mode:    modePlainKey,
		Key:     base64.StdEncoding.EncodeToString(dataKey),
	}
	return json.Marshal(env)
}

func encodeWrappedEnvelope(dataKey []byte, password string, params KDFParams) ([]byte, error) {
	if len(dataKey) != dataKeySize {
		return nil, errors.New("数据密钥长度无效")
	}
	if password == "" {
		return nil, ErrEmptyPassword
	}
	if !params.valid() {
		params = DefaultKDFParams()
	}
	salt, err := randomBytes(saltSize)
	if err != nil {
		return nil, err
	}
	nonce, err := randomBytes(nonceSize)
	if err != nil {
		return nil, err
	}
	pwBytes := []byte(password)
	defer clear(pwBytes)
	kek := argon2.IDKey(pwBytes, salt, params.Time, params.Memory, params.Threads, dataKeySize)
	defer clear(kek)

	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	wrapped := gcm.Seal(nil, nonce, dataKey, envelopeAAD())
	env := keyEnvelope{
		Version:    envelopeVersion,
		Mode:       modePasswordWrapped,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		Time:       params.Time,
		Memory:     params.Memory,
		Threads:    params.Threads,
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		WrappedKey: base64.StdEncoding.EncodeToString(wrapped),
	}
	return json.Marshal(env)
}

func parseEnvelope(raw []byte) (*keyEnvelope, error) {
	var env keyEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("%w：%v", ErrCorruptedEnvelope, err)
	}
	if env.Version != envelopeVersion {
		return nil, fmt.Errorf("%w：不支持的版本 %d", ErrCorruptedEnvelope, env.Version)
	}
	switch env.Mode {
	case modePlainKey:
		if env.Key == "" || env.WrappedKey != "" || env.Salt != "" || env.Nonce != "" {
			return nil, fmt.Errorf("%w：密钥条目字段冲突", ErrCorruptedEnvelope)
		}
		decoded, err := base64.StdEncoding.DecodeString(env.Key)
		if err != nil || len(decoded) != dataKeySize {
			return nil, fmt.Errorf("%w：明文密钥格式无效", ErrCorruptedEnvelope)
		}
		clear(decoded)
		return &env, nil
	case modePasswordWrapped:
		if env.Key != "" {
			return nil, fmt.Errorf("%w：受保护条目不得包含明文密钥", ErrCorruptedEnvelope)
		}
		params := KDFParams{Time: env.Time, Memory: env.Memory, Threads: env.Threads}
		if !params.valid() {
			return nil, fmt.Errorf("%w：派生参数无效", ErrCorruptedEnvelope)
		}
		salt, err := base64.StdEncoding.DecodeString(env.Salt)
		if err != nil || len(salt) < saltSize {
			return nil, fmt.Errorf("%w：盐值格式无效", ErrCorruptedEnvelope)
		}
		nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
		if err != nil || len(nonce) != nonceSize {
			return nil, fmt.Errorf("%w：随机数格式无效", ErrCorruptedEnvelope)
		}
		wrapped, err := base64.StdEncoding.DecodeString(env.WrappedKey)
		if err != nil || len(wrapped) != dataKeySize+16 {
			return nil, fmt.Errorf("%w：密文密钥长度无效", ErrCorruptedEnvelope)
		}
		return &env, nil
	default:
		return nil, fmt.Errorf("%w：未知保护方式 %q", ErrCorruptedEnvelope, env.Mode)
	}
}

func extractPlainKey(env *keyEnvelope) ([]byte, error) {
	if env == nil || env.Mode != modePlainKey {
		return nil, ErrCorruptedEnvelope
	}
	key, err := base64.StdEncoding.DecodeString(env.Key)
	if err != nil || len(key) != dataKeySize {
		return nil, ErrCorruptedEnvelope
	}
	return key, nil
}

func unwrapDataKey(env *keyEnvelope, password string) ([]byte, error) {
	if env == nil || env.Mode != modePasswordWrapped {
		return nil, ErrCorruptedEnvelope
	}
	if password == "" {
		return nil, ErrWrongPassword
	}
	salt, err := base64.StdEncoding.DecodeString(env.Salt)
	if err != nil || len(salt) < saltSize {
		return nil, ErrCorruptedEnvelope
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil || len(nonce) != nonceSize {
		return nil, ErrCorruptedEnvelope
	}
	wrapped, err := base64.StdEncoding.DecodeString(env.WrappedKey)
	if err != nil || len(wrapped) != dataKeySize+16 {
		return nil, ErrCorruptedEnvelope
	}
	pwBytes := []byte(password)
	defer clear(pwBytes)
	kek := argon2.IDKey(pwBytes, salt, env.Time, env.Memory, env.Threads, dataKeySize)
	defer clear(kek)

	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, wrapped, envelopeAAD())
	if err != nil {
		return nil, ErrWrongPassword
	}
	if len(plain) != dataKeySize {
		clear(plain)
		return nil, ErrCorruptedEnvelope
	}
	return plain, nil
}

func keysEqual(a, b []byte) bool {
	return len(a) == dataKeySize && len(b) == dataKeySize && subtle.ConstantTimeCompare(a, b) == 1
}

// encryptPayload 使用 AES-256-GCM 和每次随机生成的随机数加密数据。
func encryptPayload(key, aad, plaintext []byte) ([]byte, error) {
	if len(key) != dataKeySize {
		return nil, errors.New("加密密钥不可用")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce, err := randomBytes(nonceSize)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 1+nonceSize, 1+nonceSize+len(plaintext)+gcm.Overhead())
	out[0] = cipherVersion
	copy(out[1:], nonce)
	return gcm.Seal(out, nonce, plaintext, aad), nil
}

// decryptPayload 验证版本号、附加认证数据与认证标签并解密数据。
func decryptPayload(key, aad, ciphertext []byte) ([]byte, error) {
	if len(key) != dataKeySize {
		return nil, errors.New("解密密钥不可用")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < 1+nonceSize+gcm.Overhead() || ciphertext[0] != cipherVersion {
		return nil, ErrDecryptFailed
	}
	nonce := ciphertext[1 : 1+nonceSize]
	sealed := ciphertext[1+nonceSize:]
	plain, err := gcm.Open(nil, nonce, sealed, aad)
	if err != nil {
		return nil, ErrDecryptFailed
	}
	return plain, nil
}

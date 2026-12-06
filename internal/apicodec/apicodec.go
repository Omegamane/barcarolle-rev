// Package apicodec is the Go port of tools/apicodec.py, the game's API wire codec (client v1.0.5 and v1.23.0: unchanged).
//
//	payload d = urlsafe_b64('-','_', pad '.')(AES-256-CBC-PKCS7(msgpack(map), key, iv))
//	hash    h = hex(SHA-256(d))
//	key/iv    = UnpackToken(token48): key[i]=t[(13+3i)%32], iv[i]=t[32+(9+3i)%16]
//
// See notes/protocol.md ("HTTP request", "HTTP response", "Tokens").
package apicodec

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"

	"barcarolle-rev/internal/msgpack"
)

// DefaultToken is the built-in token (App.AppApiClient.ńPsHFD6aa, 0xB288EC), used for
// unauthenticated calls and for OwnerStartup before the client has a cipherToken.
var DefaultToken = mustHex("0b3d7ea75fd501ad1d4a1d2013ac5e0cda27bf7aaaf43d227d3c56d2a8ae766c" +
	"be3a4e065e422a61504861b4a79e80cd")

// Asset bundle path hashing (AssetBundleDownloadUtility.HASH_SALT / HASH_COUNT).
const (
	AssetHashSalt  = "riznqfd7sj5rtw8gvfbur4fysdferto834hvfnds8"
	AssetHashCount = 11
	PlatformName   = "DmmAndroid"
)

var b64 = base64.URLEncoding.WithPadding('.')

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// UnpackToken derives the AES key and IV from a 48-byte token (App.AppApiClient.ńmtjF8aMq, 0xB29324).
func UnpackToken(t []byte) (key, iv []byte, err error) {
	if len(t) != 48 {
		return nil, nil, fmt.Errorf("token must be 48 bytes, got %d", len(t))
	}
	key = make([]byte, 32)
	iv = make([]byte, 16)
	for i := range key {
		key[i] = t[(13+3*i)%32]
	}
	for i := range iv {
		iv[i] = t[32+(9+3*i)%16]
	}
	return key, iv, nil
}

// B64Encode is GameFrame.CryptoUtility.encodeAtURLSafeBase64 (padding '.').
func B64Encode(b []byte) string { return b64.EncodeToString(b) }

// B64Decode accepts '.'-padded, '='-padded or unpadded input.
func B64Decode(s string) ([]byte, error) {
	s = strings.TrimSpace(strings.ReplaceAll(s, "=", "."))
	if m := len(s) % 4; m != 0 {
		s += strings.Repeat(".", 4-m)
	}
	return b64.DecodeString(s)
}

// Hash returns hex(SHA-256(d)).
func Hash(d string) string {
	s := sha256.Sum256([]byte(d))
	return hex.EncodeToString(s[:])
}

// Seal encrypts an encoded msgpack payload.
func Seal(plain []byte, token []byte) (d, h string, err error) {
	key, iv, err := UnpackToken(token)
	if err != nil {
		return "", "", err
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return "", "", err
	}
	pad := 16 - len(plain)%16
	buf := append(append([]byte(nil), plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	cipher.NewCBCEncrypter(blk, iv).CryptBlocks(buf, buf)
	d = B64Encode(buf)
	return d, Hash(d), nil
}

// SealValue msgpack-encodes v and seals it.
func SealValue(v any, token []byte) (d, h string, err error) {
	plain, err := msgpack.Marshal(v)
	if err != nil {
		return "", "", err
	}
	return Seal(plain, token)
}

// ErrHash means h != hex(sha256(d)); ErrPadding usually means the wrong token.
var (
	ErrHash    = errors.New("hash mismatch")
	ErrPadding = errors.New("bad padding (wrong token?)")
)

// Open decrypts (d, h) to the msgpack plaintext.
func Open(d, h string, token []byte, verify bool) ([]byte, error) {
	if verify && !strings.EqualFold(Hash(d), h) {
		return nil, ErrHash
	}
	key, iv, err := UnpackToken(token)
	if err != nil {
		return nil, err
	}
	enc, err := B64Decode(d)
	if err != nil {
		return nil, err
	}
	if len(enc) == 0 || len(enc)%16 != 0 {
		return nil, fmt.Errorf("ciphertext length %d is not a multiple of 16", len(enc))
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	p := make([]byte, len(enc))
	cipher.NewCBCDecrypter(blk, iv).CryptBlocks(p, enc)
	pad := int(p[len(p)-1])
	if pad < 1 || pad > 16 || !bytes.Equal(p[len(p)-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
		return nil, ErrPadding
	}
	return p[:len(p)-pad], nil
}

// OpenValue decrypts and decodes (d, h).
func OpenValue(d, h string, token []byte) (any, error) {
	p, err := Open(d, h, token, true)
	if err != nil {
		return nil, err
	}
	return msgpack.Unmarshal(p)
}

// EncodeForm builds the "d=…&h=…" body.
func EncodeForm(d, h string) string {
	return url.Values{"d": {d}, "h": {h}}.Encode()
}

// DecodeForm reads d and h from a form body or query string.
func DecodeForm(body string) (d, h string, err error) {
	q, err := url.ParseQuery(body)
	if err != nil {
		return "", "", err
	}
	if _, ok := q["d"]; !ok {
		return "", "", errors.New("no d field")
	}
	if _, ok := q["h"]; !ok {
		return "", "", errors.New("no h field")
	}
	return q.Get("d"), q.Get("h"), nil
}

// MakeSHA256Hash is GameFrame.HashUtility.makeSha256Hash (0x1100A98): SHA-256 of UTF-8(text+salt),
// repeated loop times; before every round after the first each byte is XOR'd with 0x2C.
func MakeSHA256Hash(text, salt string, loop int) string {
	b := []byte(text + salt)
	for i := 0; i < loop; i++ {
		if i > 0 {
			for j := range b {
				b[j] ^= 0x2C
			}
		}
		s := sha256.Sum256(b)
		b = s[:]
	}
	return hex.EncodeToString(b)
}

// AssetBundleFilePath maps a bundle name to its CDN path:
// "adventure/advbg/bg_adv_0009.assetbundle" -> "adventure/advbg/<sha>.assetbundle".
func AssetBundleFilePath(bundleName string) string {
	dir, file := path.Split(bundleName)
	ext := path.Ext(file)
	stem := strings.TrimSuffix(file, ext)
	return dir + MakeSHA256Hash(stem, AssetHashSalt, AssetHashCount) + ext
}

// MasterCacheToken is App.MasterDataDownloadUtility.makeCacheToken.
func MasterCacheToken(masterDataType, versionCode int) string {
	return fmt.Sprintf("%d.%d", masterDataType, versionCode)
}

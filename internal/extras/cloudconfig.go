package extras

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strings"
)

// encodeConfig writes the content of a cloud config as tablets read it; they
// ignore plain JSON. It is AES-256-CBC with the key and IV in front, so it only
// obscures: padding length, then numbered 32-byte blocks of key, IV, ciphertext
// and padding, all in hex. The same content always encodes the same way.
func encodeConfig(content string) string {
	// Tablets strip no cipher padding, and JSON may end in spaces.
	plain := []byte(content + strings.Repeat(" ", -len(content)&(aes.BlockSize-1)))
	key := sha256.Sum256(plain)
	seed := sha256.Sum256(key[:])
	iv := seed[:aes.BlockSize]
	data := append(key[:], iv...)
	data = append(data, plain...)
	block, _ := aes.NewCipher(key[:]) // 32 bytes are always a valid key
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(data[len(data)-len(plain):], plain)
	padding := -len(data) & 31
	data = append(data, make([]byte, padding)...)
	out := binary.LittleEndian.AppendUint32(nil, uint32(padding))
	for i := 0; i < len(data); i += 32 {
		out = binary.LittleEndian.AppendUint32(out, uint32(i/32))
		out = append(out, data[i:i+32]...)
	}
	return hex.EncodeToString(out)
}

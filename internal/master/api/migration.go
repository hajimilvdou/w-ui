package api

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"

	"golang.org/x/crypto/scrypt"
)

// --- 验证器与迁移包共用密码派生算法。每次加密生成独立盐和随机 nonce ---
func passwordCipher(password string, salt []byte) (cipher.AEAD, error) {
	key, err := scrypt.Key([]byte(password), salt, 32768, 8, 1, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

const (
	maxBackupUpload = 200 << 20
	migrationMagic  = "WUI-MIG1"
	migrationBlock  = 1 << 20
)

var errMigration = errors.New("迁移密码错误或文件已损坏")

// --- 包头由版本、16 字节盐、原始长度组成。每块认证整个包头和偏移，禁止截断及换序 ---
type migrationStream struct {
	aad    [40]byte
	aead   cipher.AEAD
	buffer []byte
	source io.Reader
	plain  []byte
	size   int64
	offset int64
}

func newMigrationStream(src io.Reader, password string, size int64) (*migrationStream, error) {
	s := &migrationStream{source: src, size: size}
	header := s.aad[:32]
	salt := header[8:24]
	if size > 0 {
		copy(header, migrationMagic)
		rand.Read(salt)
		binary.BigEndian.PutUint64(header[24:], uint64(size))
	} else {
		if _, err := io.ReadFull(src, header); err != nil || string(header[:8]) != migrationMagic {
			return nil, errMigration
		}
		s.size = int64(binary.BigEndian.Uint64(header[24:]))
	}
	if s.size <= 0 || s.size > maxBackupUpload {
		return nil, errMigration
	}
	key, err := passwordCipher(password, salt)
	if err != nil {
		return nil, err
	}
	s.aead = key
	s.buffer = make([]byte, migrationBlock+key.Overhead())
	return s, nil
}

func (s *migrationStream) encodedSize() int64 {
	blocks := (s.size + migrationBlock - 1) / migrationBlock
	return 32 + s.size + blocks*int64(s.aead.Overhead())
}

func (s *migrationStream) blockSize() int64 {
	binary.BigEndian.PutUint64(s.aad[32:], uint64(s.offset))
	return min(migrationBlock, s.size-s.offset)
}

func (s *migrationStream) encrypt(dst io.Writer) error {
	if _, err := dst.Write(s.aad[:32]); err != nil {
		return err
	}
	for s.offset < s.size {
		n := s.blockSize()
		if _, err := io.ReadFull(s.source, s.buffer[:n]); err != nil {
			return err
		}
		block := s.aead.Seal(s.buffer[:0], nil, s.buffer[:n], s.aad[:])
		if _, err := dst.Write(block); err != nil {
			return err
		}
		s.offset += n
	}
	return nil
}

// Read 解密一块后再交给候选库。校验未完成时不切换活动库。
func (s *migrationStream) Read(p []byte) (int, error) {
	if len(s.plain) == 0 {
		if s.offset == s.size {
			return 0, io.EOF
		}
		n := s.blockSize()
		block := s.buffer[:n+int64(s.aead.Overhead())]
		if _, err := io.ReadFull(s.source, block); err != nil {
			return 0, errMigration
		}
		plain, err := s.aead.Open(block[:0], nil, block, s.aad[:])
		if err != nil {
			return 0, errMigration
		}
		s.plain = plain
		s.offset += n
	}
	n := copy(p, s.plain)
	s.plain = s.plain[n:]
	return n, nil
}

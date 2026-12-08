package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
)

const MaxUpdateBinaryBytes = 128 << 20

// RequireSHA256 normalizes raw into a lowercase 64-character SHA-256 hex digest.
func RequireSHA256(raw string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	digest, err := hex.DecodeString(value)
	if err != nil || len(digest) != sha256.Size {
		return "", errors.New("网络更新包需要有效的 SHA-256 校验值")
	}
	return value, nil
}

// CopyUpdateBinary 验证 ELF 文件头并复制一份有界的完整程序。
func CopyUpdateBinary(dst io.Writer, src io.Reader) error {
	limited := &io.LimitedReader{R: src, N: MaxUpdateBinaryBytes + 1}
	var header [4]byte
	if _, err := io.ReadFull(limited, header[:]); err != nil {
		return err
	}
	if header != [4]byte{0x7f, 'E', 'L', 'F'} {
		return errors.New("更新文件不是 Linux ELF 二进制")
	}
	if _, err := dst.Write(header[:]); err != nil {
		return err
	}
	if _, err := io.Copy(dst, limited); err != nil {
		return err
	}
	if limited.N == 0 {
		return errors.New("更新文件超过 128 MiB")
	}
	return nil
}

package api

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/scrypt"
	"gorm.io/gorm"

	"w-ui/internal/master/store"
)

var errOTP = errors.New("验证码无效、已使用或已过期")
var otpEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// --- RFC 6238，兼容常用验证器的 SHA1、六位数字与 30 秒周期 ---
func totpCode(secret []byte, step int64) string {
	mac := hmac.New(sha1.New, secret)
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(step))
	mac.Write(counter[:])
	digest := mac.Sum(nil)
	offset := digest[len(digest)-1] & 15
	value := binary.BigEndian.Uint32(digest[offset:]) & 0x7fffffff
	return fmt.Sprintf("%06d", value%1000000)
}

func matchingStep(secret []byte, code string, now time.Time, last int64) (int64, error) {
	step := now.Unix() / 30
	for _, n := range []int64{step, step - 1, step + 1} {
		if n > last && subtle.ConstantTimeCompare([]byte(totpCode(secret, n)), []byte(code)) == 1 {
			return n, nil
		}
	}
	return 0, errOTP
}

// --- 密钥随管理员密码加密。恢复备份会轮换会话密钥，不能依赖它来解密验证器 ---
func otpCipher(password string, salt []byte) (cipher.AEAD, error) {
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

func sealTOTP(secret []byte, password string) ([]byte, error) {
	var salt [16]byte
	rand.Read(salt[:])
	c, err := otpCipher(password, salt[:])
	if err != nil {
		return nil, err
	}
	return c.Seal(salt[:], nil, secret, nil), nil
}

func openTOTP(data []byte, password string) ([]byte, error) {
	if len(data) < 16 {
		return nil, errors.New("验证器密钥不完整")
	}
	c, err := otpCipher(password, data[:16])
	if err != nil {
		return nil, err
	}
	return c.Open(nil, nil, data[16:], nil)
}

func recoveryHash(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

func recoveryCodes() ([]string, string) {
	codes := make([]string, 10)
	hashes := make([]string, len(codes))
	for i := range codes {
		var buf [10]byte
		rand.Read(buf[:])
		codes[i] = otpEncoding.EncodeToString(buf[:])
		hashes[i] = recoveryHash(codes[i])
	}
	return codes, strings.Join(hashes, " ")
}

// --- 条件更新只允许一个并发请求消耗同一验证码或恢复码 ---
func verifyAdminOTP(db *gorm.DB, adm *store.AdminUser, password, code string, now time.Time) error {
	code = strings.ToUpper(strings.TrimSpace(code))
	q := db.Model(&store.AdminUser{}).Where("id = ? AND totp_secret = ?", adm.ID, adm.TOTPSecret)
	var result *gorm.DB
	switch len(code) {
	case 6:
		secret, err := openTOTP(adm.TOTPSecret, password)
		if err != nil {
			return err
		}
		step, err := matchingStep(secret, code, now, adm.TOTPLastStep)
		if err != nil {
			return err
		}
		result = q.Where("totp_last_step < ?", step).Update("totp_last_step", step)
	case 16:
		hashes := strings.Fields(adm.RecoveryHashes)
		i := slices.Index(hashes, recoveryHash(code))
		if i < 0 {
			return errOTP
		}
		result = q.Where("recovery_hashes = ?", adm.RecoveryHashes).Update("recovery_hashes", strings.Join(slices.Delete(hashes, i, i+1), " "))
	default:
		return errOTP
	}
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errOTP
	}
	return nil
}

func writeOTPError(w http.ResponseWriter, err error) {
	if errors.Is(err, errOTP) {
		writeErr(w, http.StatusUnauthorized, errOTP.Error())
		return
	}
	writeErr(w, 500, "二步验证失败，请检查管理员数据")
}

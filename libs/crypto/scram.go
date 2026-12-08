package crypto

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// SCRAMIterations is PostgreSQL's default scram_iterations.
const SCRAMIterations = 4096

const scramSaltLen = 16

// SCRAMVerifier returns a PostgreSQL SCRAM-SHA-256 verifier for password:
// "SCRAM-SHA-256$<iterations>:<salt>$<StoredKey>:<ServerKey>". Pigeon stores
// only this; the proxy uses it as role_secret and compute_ctl writes it
// unchanged as the role's password.
//
// PostgreSQL applies SASLprep to the password; for printable ASCII that is
// the identity, which is all GeneratePassword produces. Callers must reject
// other user-supplied passwords or normalize them first.
func SCRAMVerifier(password string) (string, error) {
	salt := make([]byte, scramSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	return scramVerifier(password, salt, SCRAMIterations)
}

func scramVerifier(password string, salt []byte, iterations int) (string, error) {
	if !IsPrintableASCII(password) {
		return "", errors.New("crypto: password must be printable ASCII")
	}
	salted, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	if err != nil {
		return "", err
	}
	clientKey := hmacSHA256(salted, "Client Key")
	storedKey := sha256.Sum256(clientKey)
	serverKey := hmacSHA256(salted, "Server Key")
	enc := base64.StdEncoding
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", iterations,
		enc.EncodeToString(salt), enc.EncodeToString(storedKey[:]), enc.EncodeToString(serverKey)), nil
}

func hmacSHA256(key []byte, msg string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}

// ValidateSCRAMVerifier checks the verifier's syntax.
func ValidateSCRAMVerifier(v string) error {
	rest, ok := strings.CutPrefix(v, "SCRAM-SHA-256$")
	if !ok {
		return errors.New("crypto: not a SCRAM-SHA-256 verifier")
	}
	params, keys, ok := strings.Cut(rest, "$")
	if !ok {
		return errors.New("crypto: malformed SCRAM verifier")
	}
	iter, salt, ok := strings.Cut(params, ":")
	if n, err := strconv.Atoi(iter); !ok || err != nil || n < 1 {
		return errors.New("crypto: bad SCRAM iteration count")
	}
	if _, err := base64.StdEncoding.DecodeString(salt); err != nil {
		return errors.New("crypto: bad SCRAM salt")
	}
	stored, server, ok := strings.Cut(keys, ":")
	for _, k := range []string{stored, server} {
		b, err := base64.StdEncoding.DecodeString(k)
		if !ok || err != nil || len(b) != sha256.Size {
			return errors.New("crypto: bad SCRAM key")
		}
	}
	return nil
}

// IsPrintableASCII reports whether s is non-empty printable ASCII.
func IsPrintableASCII(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

const passwordAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// PasswordLength gives about 190 bits of entropy.
const PasswordLength = 32

// GeneratePassword returns a random alphanumeric password. It is shown to
// the caller once; only its SCRAM verifier is stored.
func GeneratePassword() string {
	return randomFrom(passwordAlphabet, PasswordLength)
}

func randomFrom(alphabet string, n int) string {
	b := make([]byte, n)
	// Rejection sampling keeps the distribution uniform.
	limit := byte(256 - 256%len(alphabet))
	buf := make([]byte, 1)
	for i := 0; i < n; {
		if _, err := rand.Read(buf); err != nil {
			panic(err) // crypto/rand never fails on supported platforms
		}
		if buf[0] < limit {
			b[i] = alphabet[int(buf[0])%len(alphabet)]
			i++
		}
	}
	return string(b)
}

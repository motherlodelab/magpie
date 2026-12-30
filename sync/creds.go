package sync

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/zalando/go-keyring"
)

const keyringService = "magpie"

// Keyring slots for BYO S3/R2 workspace sync credentials (shared by CLI and Desktop).
const (
	KeyringS3AccessKeySlot = "sync:s3:access_key"
	KeyringS3SecretKeySlot = "sync:s3:secret_key"
)

// Environment variable fallbacks for S3/R2 sync credentials.
const (
	EnvS3AccessKey = "MAGPIE_SYNC_S3_ACCESS_KEY"
	EnvS3SecretKey = "MAGPIE_SYNC_S3_SECRET_KEY"
)

// ErrMissingS3Credentials indicates S3/R2 access or secret key is absent.
var ErrMissingS3Credentials = errors.New("sync: S3 credentials not configured")

// ResolveS3Credentials resolves S3 access & secret keys in precedence order:
// explicit override > env (MAGPIE_SYNC_S3_*) > OS keyring ("magpie" / "sync:s3:*").
func ResolveS3Credentials(accessOverride, secretOverride string) (accessKey, secretKey string) {
	accessKey = strings.TrimSpace(accessOverride)
	if accessKey == "" {
		accessKey = strings.TrimSpace(os.Getenv(EnvS3AccessKey))
	}
	if accessKey == "" {
		if v, err := keyring.Get(keyringService, KeyringS3AccessKeySlot); err == nil {
			accessKey = strings.TrimSpace(v)
		}
	}

	secretKey = strings.TrimSpace(secretOverride)
	if secretKey == "" {
		secretKey = strings.TrimSpace(os.Getenv(EnvS3SecretKey))
	}
	if secretKey == "" {
		if v, err := keyring.Get(keyringService, KeyringS3SecretKeySlot); err == nil {
			secretKey = strings.TrimSpace(v)
		}
	}
	return accessKey, secretKey
}

// SaveS3Credentials persists S3 access & secret keys strictly in the OS keyring.
func SaveS3Credentials(accessKey, secretKey string) error {
	accessKey = strings.TrimSpace(accessKey)
	secretKey = strings.TrimSpace(secretKey)
	if accessKey == "" || secretKey == "" {
		return fmt.Errorf("%w: both access key and secret key are required", ErrMissingS3Credentials)
	}
	if err := keyring.Set(keyringService, KeyringS3AccessKeySlot, accessKey); err != nil {
		return fmt.Errorf("sync: store S3 access key in keyring (set %s instead): %w", EnvS3AccessKey, err)
	}
	if err := keyring.Set(keyringService, KeyringS3SecretKeySlot, secretKey); err != nil {
		return fmt.Errorf("sync: store S3 secret key in keyring (set %s instead): %w", EnvS3SecretKey, err)
	}
	return nil
}

// DeleteS3Credentials removes stored S3 sync credentials from the OS keyring.
func DeleteS3Credentials() error {
	if err := keyring.Delete(keyringService, KeyringS3AccessKeySlot); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return fmt.Errorf("sync: delete S3 access key from keyring: %w", err)
	}
	if err := keyring.Delete(keyringService, KeyringS3SecretKeySlot); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return fmt.Errorf("sync: delete S3 secret key from keyring: %w", err)
	}
	return nil
}

// HasS3Credentials reports whether both S3 access and secret keys are available.
func HasS3Credentials() bool {
	a, s := ResolveS3Credentials("", "")
	return a != "" && s != ""
}

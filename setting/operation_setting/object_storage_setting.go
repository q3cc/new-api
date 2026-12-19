package operation_setting

import (
	"os"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/config"
)

// ObjectStorageSetting points chat content at an S3-compatible bucket, so
// clients upload and download it directly with short-lived signed links and
// the server keeps only metadata. With Enabled off, or a feature switch off,
// that feature keeps storing content in the database.
//
// The bucket must not use server-side encryption: Rainyun ROS rejects every
// upload once bucket default encryption is set.
type ObjectStorageSetting struct {
	Enabled   bool   `json:"enabled"`
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	PathStyle bool   `json:"path_style"`
	// AccessKeyId and Secret may instead come from OBJECT_STORAGE_ACCESS_KEY_ID
	// and OBJECT_STORAGE_SECRET, which take precedence. The option key ends in
	// "secret", so the options API never returns it.
	AccessKeyId string `json:"access_key_id"`
	Secret      string `json:"secret"`
	// PresignTTLSeconds is how long a signed link stays valid.
	PresignTTLSeconds int `json:"presign_ttl_seconds"`
	// SyncEnabled moves Lyra Box chat sync content to the bucket.
	SyncEnabled bool `json:"sync_enabled"`
	// PlaygroundEnabled moves playground conversation messages to the bucket.
	PlaygroundEnabled bool `json:"playground_enabled"`
	// The bucket bills download traffic, so each user may have at most this
	// much signed for download, and for upload, per day.
	DailyDownloadMegabytesPerUser int `json:"daily_download_megabytes_per_user"`
	DailyUploadMegabytesPerUser   int `json:"daily_upload_megabytes_per_user"`
}

const (
	objectStorageMaxTTLSeconds    = 3600
	objectStorageMaxDailyMegabyte = 1_000_000
)

var objectStorageSetting = ObjectStorageSetting{
	Region:                        "us-east-1",
	PathStyle:                     true,
	PresignTTLSeconds:             300,
	DailyDownloadMegabytesPerUser: 5 << 10,
	DailyUploadMegabytesPerUser:   5 << 10,
}

func init() {
	config.GlobalConfig.Register("object_storage_setting", &objectStorageSetting)
}

func GetObjectStorageSetting() *ObjectStorageSetting {
	return &objectStorageSetting
}

// ObjectStorageCredentials returns the access key pair, preferring the
// environment over the stored options.
func (s *ObjectStorageSetting) ObjectStorageCredentials() (accessKeyID string, secret string) {
	accessKeyID = strings.TrimSpace(os.Getenv("OBJECT_STORAGE_ACCESS_KEY_ID"))
	secret = strings.TrimSpace(os.Getenv("OBJECT_STORAGE_SECRET"))
	if accessKeyID == "" || secret == "" {
		accessKeyID, secret = strings.TrimSpace(s.AccessKeyId), strings.TrimSpace(s.Secret)
	}
	return accessKeyID, secret
}

// ValidateObjectStorageOption bounds the numeric object storage options
// before they are saved.
func ValidateObjectStorageOption(key, value string) error {
	var low, high int
	switch key {
	case "object_storage_setting.presign_ttl_seconds":
		low, high = 60, objectStorageMaxTTLSeconds
	case "object_storage_setting.daily_download_megabytes_per_user", "object_storage_setting.daily_upload_megabytes_per_user":
		low, high = 1, objectStorageMaxDailyMegabyte
	default:
		return nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || n < low || n > high {
		return common.NewMessage("The value must be between {{min}} and {{max}}", map[string]any{"min": low, "max": high})
	}
	return nil
}

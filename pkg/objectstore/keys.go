package objectstore

import (
	"fmt"
	"path"
	"strings"
)

// Object layout, one prefix per user:
//
//	u/{uid}/sync/{sessionId}/{generation}/{sha256}.gz        a Lyra Box chat session
//	u/{uid}/pg/{conversationId}/seg/{generation}/{sha256}.json.gz  a playground message segment
//
// Each upload gets a fresh generation even when restoring earlier content.
// Legacy objects lack this directory and remain readable.

// UserPrefix holds every object of one user.
func UserPrefix(userID int) string {
	return fmt.Sprintf("u/%d/", userID)
}

// SyncSessionKey is where one upload of a chat session lives.
func SyncSessionKey(userID int, sessionID, sha256Hex string) string {
	return fmt.Sprintf("u/%d/sync/%s/%s.gz", userID, sessionID, sha256Hex)
}

// PlaygroundSegmentKey is where one segment of playground messages lives.
func PlaygroundSegmentKey(userID int, conversationID, sha256Hex string) string {
	return fmt.Sprintf("u/%d/pg/%s/seg/%s.json.gz", userID, conversationID, sha256Hex)
}

// PlaygroundConversationPrefix holds every segment of one conversation.
func PlaygroundConversationPrefix(userID int, conversationID string) string {
	return fmt.Sprintf("u/%d/pg/%s/", userID, conversationID)
}

// VersionedKey scopes a logical, content-addressed name to one physical upload.
func VersionedKey(logical, generation string) string {
	if generation == "" {
		return logical
	}
	dir, file := path.Split(logical)
	return dir + generation + "/" + file
}

// Generation matches a stored key against the exact user, conversation and hash.
func Generation(key, logical string) (string, bool) {
	if key == logical {
		return "", true
	}
	dir, file := path.Split(logical)
	version, ok := strings.CutPrefix(key, dir)
	if !ok {
		return "", false
	}
	version, ok = strings.CutSuffix(version, "/"+file)
	return version, ok && len(version) == 32 && !strings.Contains(version, "/")
}

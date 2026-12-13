package objectstore

import "fmt"

// Object layout, one prefix per user:
//
//	u/{uid}/sync/{sessionId}/{sha256}.gz        a Lyra Box chat session
//	u/{uid}/pg/{conversationId}/seg/{sha256}.json.gz  a playground message segment
//
// Keys are content addressed: an object never changes under its key. The
// server builds every key from the signed-in user; clients only name hashes.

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

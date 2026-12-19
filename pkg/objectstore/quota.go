package objectstore

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
)

// Direction names a daily transfer allowance.
type Direction string

const (
	Download Direction = "down"
	Upload   Direction = "up"
)

// ObjectCharge is one object a client asks to move.
type ObjectCharge struct {
	Key  string
	Size int64
}

// The bucket bills download traffic, so signing a link is charged against a
// per-user daily byte allowance. An object signed again within the same TTL
// window is not charged twice: a client reopening a conversation gets the
// same link and normally its own cache answers.
//
// The day is the server's local calendar day. Counters live in Redis when it
// is enabled, otherwise in this process.

// chargeScript adds ARGV[1] bytes to KEYS[1] unless that would pass ARGV[2],
// returning 1 when charged.
const chargeScript = `
local used = tonumber(redis.call('GET', KEYS[1]) or '0')
if used + tonumber(ARGV[1]) > tonumber(ARGV[2]) then return 0 end
redis.call('INCRBY', KEYS[1], ARGV[1])
redis.call('EXPIRE', KEYS[1], ARGV[3])
return 1`

var memoryQuota = struct {
	sync.Mutex
	day     string
	used    map[string]int64
	charged map[string]time.Time
}{used: map[string]int64{}, charged: map[string]time.Time{}}

// Charge counts objects against a user's daily allowance of limit bytes. It
// charges all of them or, when they do not fit, none and returns false.
// Objects charged within the current window of window length are free.
func Charge(ctx context.Context, userID int, direction Direction, objects []ObjectCharge, limit int64, window time.Duration) (bool, error) {
	now := time.Now()
	day := now.Format("20060102")
	windowID := windowStart(now, window).Unix()
	if common.RedisEnabled {
		return chargeRedis(ctx, userID, direction, objects, limit, window, day, windowID)
	}

	memoryQuota.Lock()
	defer memoryQuota.Unlock()
	if memoryQuota.day != day {
		memoryQuota.day, memoryQuota.used = day, map[string]int64{}
	}
	for key, expiresAt := range memoryQuota.charged {
		if now.After(expiresAt) {
			delete(memoryQuota.charged, key)
		}
	}
	counter := fmt.Sprintf("%d:%s", userID, direction)
	var total int64
	var fresh []string
	for _, object := range objects {
		seen := fmt.Sprintf("%s:%d:%s", counter, windowID, object.Key)
		if _, ok := memoryQuota.charged[seen]; ok || object.Size <= 0 {
			continue
		}
		total += object.Size
		fresh = append(fresh, seen)
	}
	// As with Redis, objects already charged in this window always fit.
	if total > 0 && memoryQuota.used[counter]+total > limit {
		return false, nil
	}
	memoryQuota.used[counter] += total
	for _, seen := range fresh {
		memoryQuota.charged[seen] = windowStart(now, window).Add(window)
	}
	return true, nil
}

func chargeRedis(ctx context.Context, userID int, direction Direction, objects []ObjectCharge, limit int64, window time.Duration, day string, windowID int64) (bool, error) {
	counter := fmt.Sprintf("objquota:%d:%s:%s", userID, direction, day)
	var total int64
	var fresh []string
	for _, object := range objects {
		if object.Size <= 0 {
			continue
		}
		seen := fmt.Sprintf("objquota:seen:%d:%s:%d:%s", userID, direction, windowID, object.Key)
		exists, err := common.RDB.Exists(ctx, seen).Result()
		if err != nil {
			return false, err
		}
		if exists > 0 {
			continue
		}
		total += object.Size
		fresh = append(fresh, seen)
	}
	if total > 0 {
		charged, err := common.RDB.Eval(ctx, chargeScript, []string{counter}, total, limit, int((48 * time.Hour).Seconds())).Int()
		if err != nil {
			return false, err
		}
		if charged == 0 {
			return false, nil
		}
	}
	for _, seen := range fresh {
		if err := common.RDB.Set(ctx, seen, 1, window).Err(); err != nil {
			return true, err
		}
	}
	return true, nil
}

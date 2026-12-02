// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package auth

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/binary"
	"fmt"
	"time"
)

func totpCounter(secret []byte, code string, now time.Time) (int64, bool) {
	if len(code) != 6 {
		return 0, false
	}

	counter := now.Unix() / 30
	for _, offset := range [...]int64{0, -1, 1} {
		step := counter + offset
		var message [8]byte
		binary.BigEndian.PutUint64(message[:], uint64(step))
		// Standard authenticator apps use HOTP with SHA-1 for six-digit TOTP.
		mac := hmac.New(sha1.New, secret)
		mac.Write(message[:])
		sum := mac.Sum(nil)
		start := sum[len(sum)-1] & 15
		value := (binary.BigEndian.Uint32(sum[start:start+4]) & 0x7fffffff) % 1000000
		if subtle.ConstantTimeCompare([]byte(fmt.Sprintf("%06d", value)), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

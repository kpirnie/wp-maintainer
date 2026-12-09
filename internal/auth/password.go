// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"strings"

	"golang.org/x/crypto/argon2"
)

const passwordParameters = "$argon2id$v=19$m=65536,t=3,p=4$"

func hashPassword(password []byte) (string, error) {
	var salt [16]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return "", err
	}
	hash := derivePassword(password, salt[:])
	defer clear(hash)
	return passwordParameters + base64.RawStdEncoding.EncodeToString(salt[:]) + "$" +
		base64.RawStdEncoding.EncodeToString(hash), nil
}

func checkPassword(encoded string, password []byte) bool {
	options, valid := strings.CutPrefix(encoded, passwordParameters)
	saltText, hashText, separator := strings.Cut(options, "$")
	salt, saltErr := base64.RawStdEncoding.DecodeString(saltText)
	want, hashErr := base64.RawStdEncoding.DecodeString(hashText)
	valid = valid && separator && saltErr == nil && hashErr == nil && len(salt) == 16 && len(want) == 32
	if !valid {
		// Unknown accounts consume the same Argon2id work as known accounts.
		salt = make([]byte, 16)
		want = make([]byte, 32)
	}
	actual := derivePassword(password, salt)
	defer clear(actual)
	return subtle.ConstantTimeCompare(actual, want) == 1 && valid
}

func derivePassword(password, salt []byte) []byte {
	return argon2.IDKey(password, salt, 3, 64*1024, 4, 32)
}

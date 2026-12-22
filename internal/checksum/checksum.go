// SPDX-License-Identifier: GPL-3.0-only

// Package checksum knows the hashes that downloads are checked against.
package checksum

import (
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"hash"
)

var algos = map[string]struct {
	new    func() hash.Hash
	length int // of the hex form
}{
	"sha1":   {sha1.New, 40},
	"sha256": {sha256.New, 64},
	"sha512": {sha512.New, 128},
}

// New returns a hash for algo, or nil if it is not one of sha1, sha256 or sha512.
func New(algo string) hash.Hash {
	a, ok := algos[algo]
	if !ok {
		return nil
	}
	return a.new()
}

// Valid reports whether sum is a lowercase hex digest of the length that algo makes.
func Valid(algo, sum string) bool {
	a, ok := algos[algo]
	if !ok || len(sum) != a.length {
		return false
	}
	for _, c := range sum {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

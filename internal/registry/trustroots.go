// SPDX-License-Identifier: Apache-2.0

package registry

// builtinTrustRoots are the registry signing keys compiled into rysh, the
// only source of keys for the reserved namespaces (@rysh, @verified). Empty
// until the first-party key exists (design 126 §5): adding one is a reviewed
// code change, never a download.
var builtinTrustRoots = []struct {
	PublicKey  string // hex, 32 bytes
	Namespaces []string
}{}

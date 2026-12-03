// SPDX-License-Identifier: Apache-2.0

package web

import "time"

// deviceJWT is a login token for a device approved with every scope on s, the
// way a browser holds one after the owner approved it (design 119 S1). Tests
// that are about something other than approval use it in place of a bare
// signJWT, which no longer opens anything.
func deviceJWT(s *Server, creds *Credentials, issued time.Time, ttl time.Duration) (string, error) {
	dev, err := s.devices().Grant("test device", "", "test", "", allRemoteScopes)
	if err != nil {
		return "", err
	}
	return signDeviceJWT(creds.SigningKey(), creds.Username, dev.ID, issued, ttl)
}

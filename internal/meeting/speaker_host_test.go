// SPDX-License-Identifier: Apache-2.0

package meeting

import "testing"

// B8-LIVE 2026-12-10: Recall's transcript link points at its regional S3
// bucket (eu-central-1-recallai-production-bot-data.s3.amazonaws.com), which
// the default rule refused, so the speaker could not prove it heard a reply.
// The rule allows Recall's own hosts and those exact bucket names for the
// regions the speaker accepts; no other S3 host.
func TestRecallHostAllowsRecallBucketsOnly(t *testing.T) {
	for _, host := range []string{
		"recall.ai",
		"eu-central-1.recall.ai",
		"eu-central-1-recallai-production-bot-data.s3.amazonaws.com",
		"us-west-2-recallai-production-bot-data.s3.amazonaws.com",
		"us-east-1-recallai-production-bot-data.s3.amazonaws.com",
		"ap-northeast-1-recallai-production-bot-data.s3.amazonaws.com",
	} {
		if !recallHost(host) {
			t.Errorf("recallHost(%q) = false, want true", host)
		}
	}
	for _, host := range []string{
		"",
		"s3.amazonaws.com",
		"recallai-production-bot-data.s3.amazonaws.com",
		"evil-recallai-production-bot-data.s3.amazonaws.com",
		"xeu-central-1-recallai-production-bot-data.s3.amazonaws.com",
		"eu-west-9-recallai-production-bot-data.s3.amazonaws.com",
		"eu-central-1-recallai-production-bot-data.s3.amazonaws.com.evil.example",
		"eu-central-1-recallai-production-bot-data.s3.eu-central-1.amazonaws.com",
		"notrecall.ai",
		"recall.ai.evil.example",
	} {
		if recallHost(host) {
			t.Errorf("recallHost(%q) = true, want false", host)
		}
	}
}

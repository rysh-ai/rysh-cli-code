// SPDX-License-Identifier: Apache-2.0

package company

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// CC2-1 (0.2.21): the desktop app's Enquiries/Orders controls write through
// the daemon on the key's EXISTING grants. Write checks everything before any
// request, reads the key's own permissions first, and sends at most one write.

type fakeWriteClient struct {
	perms    Permissions
	permsErr error
	writeErr error
	reply    json.RawMessage
	calls    []string
}

func (f *fakeWriteClient) Permissions(_ context.Context, companyID string) (Permissions, error) {
	f.calls = append(f.calls, "perms "+companyID)
	return f.perms, f.permsErr
}

func (f *fakeWriteClient) UpdateEnquiry(_ context.Context, companyID, id, status string, note *string) (json.RawMessage, error) {
	n := "<nil>"
	if note != nil {
		n = *note
	}
	f.calls = append(f.calls, "enquiry "+companyID+" "+id+" "+status+" "+n)
	return f.reply, f.writeErr
}

func (f *fakeWriteClient) SetOrderStatus(_ context.Context, companyID, id, status string) (json.RawMessage, error) {
	f.calls = append(f.calls, "order "+companyID+" "+id+" "+status)
	return f.reply, f.writeErr
}

const (
	appWriteCompany = "11111111-1111-1111-1111-111111111111"
	appWriteID      = "22222222-2222-2222-2222-222222222222"
)

var appWriteNow = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

func strp(s string) *string { return &s }

func TestWriteRefusesBadRequestsBeforeAnyCall(t *testing.T) {
	long := strings.Repeat("x", OwnerNoteMax+1)
	for name, req := range map[string]msg.MsgCompanyWrite{
		"kind":         {Kind: "invoice", ID: appWriteID, Status: "closed"},
		"id":           {Kind: "enquiry", ID: "../x", Status: "closed"},
		"enq status":   {Kind: "enquiry", ID: appWriteID, Status: "completed"},
		"order status": {Kind: "order", ID: appWriteID, Status: "contacted"},
		"note long":    {Kind: "enquiry", ID: appWriteID, Status: "closed", OwnerNote: &long},
		"order note":   {Kind: "order", ID: appWriteID, Status: "ready", OwnerNote: strp("n")},
	} {
		f := &fakeWriteClient{perms: Permissions{List: []string{"read", "enquiry.update", "order.status"}}}
		got := Write(context.Background(), f, appWriteCompany, req, appWriteNow)
		if got.Error != "bad_request" || got.Message == "" || len(f.calls) != 0 {
			t.Errorf("%s: %+v calls %v", name, got, f.calls)
		}
	}
}

func TestWriteNeedsAnActiveGrantAndSendsNothingWithout(t *testing.T) {
	for name, p := range map[string]Permissions{
		"absent":  {List: []string{"read", "order.status"}},
		"expired": {List: []string{"read", "enquiry.update"}, ExpireAt: map[string]time.Time{"enquiry.update": appWriteNow.Add(-time.Minute)}},
	} {
		f := &fakeWriteClient{perms: p}
		got := Write(context.Background(), f, appWriteCompany, msg.MsgCompanyWrite{Kind: "enquiry", ID: appWriteID, Status: "closed"}, appWriteNow)
		if got.Error != "permission_required" || got.Permission != "enquiry.update" || len(f.calls) != 1 {
			t.Errorf("%s: %+v calls %v", name, got, f.calls)
		}
	}
	f := &fakeWriteClient{permsErr: errors.New("offline")}
	got := Write(context.Background(), f, appWriteCompany, msg.MsgCompanyWrite{Kind: "order", ID: appWriteID, Status: "ready"}, appWriteNow)
	if got.Error != "write_failed" || !strings.Contains(got.Message, "offline") || len(f.calls) != 1 {
		t.Errorf("permissions unreadable: %+v calls %v", got, f.calls)
	}
}

func TestWriteSendsOneWriteOnTheGrant(t *testing.T) {
	f := &fakeWriteClient{
		perms: Permissions{List: []string{"read", "enquiry.update"}, ExpireAt: map[string]time.Time{"enquiry.update": appWriteNow.Add(48 * time.Hour)}},
		reply: json.RawMessage(`{"id":"` + appWriteID + `","status":"closed"}`),
	}
	got := Write(context.Background(), f, appWriteCompany, msg.MsgCompanyWrite{Kind: "enquiry", ID: appWriteID, Status: "closed", OwnerNote: strp("called back")}, appWriteNow)
	if got.Error != "" || string(got.Result) != string(f.reply) || got.Permission != "enquiry.update" || !got.ExpiresAt.Equal(appWriteNow.Add(48*time.Hour)) {
		t.Fatalf("got %+v", got)
	}
	want := []string{"perms " + appWriteCompany, "enquiry " + appWriteCompany + " " + appWriteID + " closed called back"}
	if strings.Join(f.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls %v", f.calls)
	}

	f = &fakeWriteClient{perms: Permissions{List: []string{"order.status"}}, reply: json.RawMessage(`{}`)}
	if got := Write(context.Background(), f, appWriteCompany, msg.MsgCompanyWrite{Kind: "order", ID: appWriteID, Status: "ready"}, appWriteNow); got.Error != "" || len(f.calls) != 2 || f.calls[1] != "order "+appWriteCompany+" "+appWriteID+" ready" {
		t.Fatalf("order: %+v calls %v", got, f.calls)
	}
}

func TestWriteNamesTheServersRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		code string
	}{
		"untick between read and write": {&PermissionError{Permission: "order.status"}, "permission_required"},
		"never for keys":                {ErrReadOnly, "not_allowed"},
		"other":                         {errors.New("HTTP 500"), "write_failed"},
	} {
		f := &fakeWriteClient{perms: Permissions{List: []string{"order.status"}}, writeErr: tc.err}
		got := Write(context.Background(), f, appWriteCompany, msg.MsgCompanyWrite{Kind: "order", ID: appWriteID, Status: "ready"}, appWriteNow)
		if got.Error != tc.code || got.Message == "" || got.Result != nil {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

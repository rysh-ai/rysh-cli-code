// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/bus"
	"github.com/rysh-ai/rysh-cli-code/internal/company"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// CC2-1: company.write round-trips through the CompanyActor — the web side's
// NATS request reaches company.Write with the bound company's id and the
// answer comes back on the request's inbox.
type recordingWriter struct{ companyID, orderID, status string }

func (r *recordingWriter) Permissions(context.Context, string) (company.Permissions, error) {
	return company.Permissions{List: []string{"order.status"}}, nil
}

func (r *recordingWriter) UpdateEnquiry(context.Context, string, string, string, *string) (json.RawMessage, error) {
	return nil, nil
}

func (r *recordingWriter) SetOrderStatus(_ context.Context, companyID, orderID, status string) (json.RawMessage, error) {
	r.companyID, r.orderID, r.status = companyID, orderID, status
	return json.RawMessage(`{"status":"ready"}`), nil
}

func (r *recordingWriter) CreateLedgerEntry(context.Context, string, msg.CompanyLedgerEntry, string) (json.RawMessage, error) {
	return nil, nil
}

func (r *recordingWriter) UpdateLedgerEntry(context.Context, string, string, msg.CompanyLedgerEntry) (json.RawMessage, error) {
	return nil, nil
}

func (r *recordingWriter) AddReceipt(context.Context, string, string, string, []byte, string) (json.RawMessage, error) {
	return nil, nil
}

func TestCompanyActorAnswersCompanyWrite(t *testing.T) {
	ns, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("embedded nats not ready")
	}
	nc, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(ns))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())

	const cid = "11111111-1111-1111-1111-111111111111"
	const oid = "22222222-2222-2222-2222-222222222222"
	w := &recordingWriter{}
	a := NewCompanyActor(nc, pub, config.CompanyConfig{ID: cid}, config.UpstreamConfig{})
	a.writer = w
	a.follower = company.New(nil, cid, "", config.UpstreamConfig{}, func(msg.CompanySnapshot) {})
	sub, err := nc.Subscribe(msg.CompanyWriteSubject(), a.handleWrite)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })

	res, err := pub.Request(msg.CompanyWriteSubject(), &msg.MsgCompanyWrite{Kind: "order", ID: oid, Status: "ready"}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := res.(*msg.MsgCompanyWriteResult)
	if !ok || r.Error != "" || string(r.Result) != `{"status":"ready"}` || r.Permission != "order.status" {
		t.Fatalf("reply %T %+v", res, res)
	}
	if w.companyID != cid || w.orderID != oid || w.status != "ready" {
		t.Fatalf("writer got %+v", w)
	}

	res, err = pub.Request(msg.CompanyWriteSubject(), &msg.MsgCompanyWrite{Kind: "enquiry", ID: oid, Status: "closed"}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if r := res.(*msg.MsgCompanyWriteResult); r.Error != "permission_required" || r.Permission != "enquiry.update" {
		t.Fatalf("no tick: %+v", r)
	}
}

// CC2-3 (security-lead N-a, ledger 420): a full 5 MiB receipt crosses the
// session bus in one company.write request. The embedded server runs with the
// bus's own max payload (NATS defaults to 1 MB, which would drop every large
// receipt).
type receiptWriter struct {
	recordingWriter
	size int
}

func (r *receiptWriter) Permissions(context.Context, string) (company.Permissions, error) {
	return company.Permissions{List: []string{"receipt.write"}}, nil
}

func (r *receiptWriter) AddReceipt(_ context.Context, _, _, _ string, data []byte, _ string) (json.RawMessage, error) {
	r.size = len(data)
	return json.RawMessage(`{"id":"r1"}`), nil
}

func TestCompanyActorCarriesAFullSizeReceipt(t *testing.T) {
	ns, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true, MaxPayload: bus.MaxPayload})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("embedded nats not ready")
	}
	nc, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(ns))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())

	const cid = "11111111-1111-1111-1111-111111111111"
	const eid = "22222222-2222-2222-2222-222222222222"
	w := &receiptWriter{}
	a := NewCompanyActor(nc, pub, config.CompanyConfig{ID: cid}, config.UpstreamConfig{})
	a.writer = w
	a.follower = company.New(nil, cid, "", config.UpstreamConfig{}, func(msg.CompanySnapshot) {})
	sub, err := nc.Subscribe(msg.CompanyWriteSubject(), a.handleWrite)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })

	data := append([]byte("%PDF-1.4\n"), bytes.Repeat([]byte("x"), company.ReceiptMaxBytes-9)...)
	res, err := pub.Request(msg.CompanyWriteSubject(), &msg.MsgCompanyWrite{Kind: "receipt", ID: eid, FileName: "big.pdf", Data: data}, 20*time.Second)
	if err != nil {
		t.Fatalf("a %d-byte receipt did not cross the bus: %v", len(data), err)
	}
	if r, ok := res.(*msg.MsgCompanyWriteResult); !ok || r.Error != "" || w.size != company.ReceiptMaxBytes {
		t.Fatalf("reply %+v, writer got %d bytes", res, w.size)
	}
}

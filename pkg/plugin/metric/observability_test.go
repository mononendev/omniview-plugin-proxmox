package metric

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	logging "github.com/omniviewdev/plugin-sdk/log"
	sdkmetric "github.com/omniviewdev/plugin-sdk/pkg/v1/metric"
	"go.opentelemetry.io/otel/attribute"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

func spanAttr(attrs []attribute.KeyValue, key string) (attribute.Value, bool) {
	for _, a := range attrs {
		if string(a.Key) == key {
			return a.Value, true
		}
	}
	return attribute.Value{}, false
}

func TestQuerySpanCountsReadsAndPoints(t *testing.T) {
	exporter, _ := captureObs(t)
	_, client := newFake(t)
	answer(t, client, current([]sdkmetric.ResourceMetricTarget{target("n", keyNode, "node/ares")}, "cpu"))
	span, ok := spanNamed(exporter, "proxmox.metric.query")
	if !ok {
		t.Fatal("no query span")
	}
	if v, _ := spanAttr(span.Attributes, "shape"); v.AsString() != "current" {
		t.Errorf("shape = %v", v)
	}
	if v, _ := spanAttr(span.Attributes, "outcome"); v.AsString() != "success" {
		t.Errorf("outcome = %v", v)
	}
	if v, _ := spanAttr(span.Attributes, "reads"); v.AsInt64() != 1 {
		t.Errorf("reads = %v", v)
	}
	if v, _ := spanAttr(span.Attributes, "points"); v.AsInt64() == 0 {
		t.Error("points not recorded")
	}
}

func TestFailedReadIsLoggedByClassWithoutText(t *testing.T) {
	exporter, sink := captureObs(t)
	f, client := newFake(t)
	f.status = http.StatusForbidden
	got := answer(t, client, current([]sdkmetric.ResourceMetricTarget{target("n", keyNode, "node/ares")}, "cpu"))
	if got[[2]string{"n", "cpu"}].Status != statusDenied {
		t.Fatalf("result = %+v", got)
	}
	var found bool
	for _, r := range sink.Records() {
		if r.Message == "metric read failed" && r.Level == logging.LevelDebug {
			found = true
		}
	}
	if !found {
		t.Error("failure not logged")
	}
	if strings.Contains(dump(exporter, sink), "Sys.Audit") {
		t.Error("response text leaked into telemetry")
	}
}

func TestGuestLookupScanEvent(t *testing.T) {
	exporter, _ := captureObs(t)
	_, client := newFake(t)
	answer(t, client, current([]sdkmetric.ResourceMetricTarget{target("v", keyVM, "qemu/101")}, "cpu"))
	span, _ := spanNamed(exporter, "proxmox.metric.query")
	for _, e := range span.Events {
		if e.Name == "guest.lookup.scan" {
			return
		}
	}
	t.Fatal("no guest.lookup.scan event")
}

func TestClientFacingMessageOmitsProviderText(t *testing.T) {
	exporter, sink := captureObs(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "provider says fake-provider-secret", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	client, err := proxmox.NewClient(proxmox.Cluster{ID: "c", URL: srv.URL, TokenID: "root@pam!t", TokenSecret: "fake-provider-secret"})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]sdkmetric.ResourceMetricTarget{
		"rrd":    target("t", keyNode, "node/ares"),
		"lookup": target("t", keyVM, "qemu/101"),
	}
	for name, tg := range cases {
		r := run(context.Background(), client, current([]sdkmetric.ResourceMetricTarget{tg}, "cpu"), now).Results[0]
		if r.Status != statusFailed {
			t.Fatalf("%s: status = %s, want failed", name, r.Status)
		}
		if !strings.Contains(r.Message, "api, HTTP 500") {
			t.Errorf("%s: message = %q, want the class", name, r.Message)
		}
		if strings.Contains(r.Message, "fake-provider-secret") || strings.Contains(r.Message, "provider says") {
			t.Errorf("%s: provider text in result: %q", name, r.Message)
		}
	}
	if strings.Contains(dump(exporter, sink), "fake-provider-secret") {
		t.Error("secret in telemetry")
	}
}

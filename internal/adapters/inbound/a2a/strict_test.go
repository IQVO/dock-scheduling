package a2a

import (
	"encoding/json"
	"strings"
	"testing"
)

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func TestDecodeStrictRefusesUnknownFieldsAndTrailingData(t *testing.T) {
	var req skillRequest
	if err := decodeStrict([]byte(`{"skill":"x","arguments":{},"extra":1}`), &req); err == nil {
		t.Error("an unknown top-level field must be refused")
	}
	if err := decodeStrict([]byte(`{"skill":"x"} {"skill":"y"}`), &req); err == nil {
		t.Error("trailing data must be refused")
	}
	if err := decodeStrict([]byte(`   `), &req); err != nil {
		t.Errorf("blank arguments decode as the empty object, got %v", err)
	}
}

func TestOptionsArgsAreStrict(t *testing.T) {
	good := `{"siteId":"WH1","direction":"INBOUND","windowStart":"2030-01-07T08:00:00Z","windowEnd":"2030-01-07T12:00:00Z"}`
	if _, prob := parseOptionsArgs(raw(good)); prob != nil {
		t.Fatalf("a valid request was refused: %s", prob.summary())
	}
	cases := map[string]string{
		"misspelled optional argument": `{"siteId":"WH1","direction":"INBOUND","windowStart":"2030-01-07T08:00:00Z","windowEnd":"2030-01-07T12:00:00Z","minuts":30}`,
		"snake_case name":              `{"site_id":"WH1","direction":"INBOUND","windowStart":"2030-01-07T08:00:00Z","windowEnd":"2030-01-07T12:00:00Z"}`,
		"deprecated alias":             `{"siteCode":"WH1","direction":"INBOUND","windowStart":"2030-01-07T08:00:00Z","windowEnd":"2030-01-07T12:00:00Z"}`,
		"write argument":               `{"siteId":"WH1","direction":"INBOUND","windowStart":"2030-01-07T08:00:00Z","windowEnd":"2030-01-07T12:00:00Z","idempotencyKey":"k"}`,
		"trailing data":                good + ` {}`,
		"wrong type":                   `{"siteId":"WH1","direction":"INBOUND","windowStart":"2030-01-07T08:00:00Z","windowEnd":"2030-01-07T12:00:00Z","doorCodes":"D1"}`,
	}
	for name, args := range cases {
		_, prob := parseOptionsArgs(raw(args))
		if prob == nil || prob.Status != 400 || prob.Type != problemBaseURI+"invalid-argument" {
			t.Errorf("%s: problem = %+v, want a 400 invalid-argument", name, prob)
		}
	}
}

func TestOptionsArgsRequiredAndBounds(t *testing.T) {
	start, end := `"windowStart":"2030-01-07T08:00:00Z"`, `"windowEnd":"2030-01-07T12:00:00Z"`
	for name, tc := range map[string]struct{ args, mention string }{
		"no site":         {`{"direction":"INBOUND",` + start + `,` + end + `}`, "siteId"},
		"no direction":    {`{"siteId":"WH1",` + start + `,` + end + `}`, "direction"},
		"no window":       {`{"siteId":"WH1","direction":"INBOUND"}`, "windowStart"},
		"bad timestamp":   {`{"siteId":"WH1","direction":"INBOUND","windowStart":"tomorrow",` + end + `}`, "windowStart"},
		"minutes too big": {`{"siteId":"WH1","direction":"INBOUND",` + start + `,` + end + `,"minutes":241}`, "minutes"},
		"minutes < 0":     {`{"siteId":"WH1","direction":"INBOUND",` + start + `,` + end + `,"minutes":-1}`, "minutes"},
		"too many doors":  {`{"siteId":"WH1","direction":"INBOUND",` + start + `,` + end + `,"doorCodes":["1","2","3","4","5","6","7","8","9","10","11"]}`, "doorCodes"},
		"blank door":      {`{"siteId":"WH1","direction":"INBOUND",` + start + `,` + end + `,"doorCodes":[" "]}`, "doorCodes"},
	} {
		_, prob := parseOptionsArgs(raw(tc.args))
		if prob == nil || prob.Status != 400 || !strings.Contains(prob.Detail, tc.mention) {
			t.Errorf("%s: problem = %+v, want a 400 naming %q", name, prob, tc.mention)
		}
	}
}

const writeWindow = `"windowStart":"2030-01-07T08:00:00Z","windowEnd":"2030-01-07T09:00:00Z"`

func TestWriteArgsPerOperationAreStrict(t *testing.T) {
	book := `{"operation":"book","idempotencyKey":"k","doorCode":"D-IN","direction":"INBOUND","carrier":"ACME",` + writeWindow + `,"asnNumbers":["ASN-1"]}`
	resched := `{"operation":"reschedule","idempotencyKey":"k","appointmentId":"appt-1",` + writeWindow + `}`
	if a, prob := parseWriteArgs(raw(book)); prob != nil || a.book == nil || a.reschedule != nil {
		t.Fatalf("book args = %+v, %v", a, prob)
	}
	if a, prob := parseWriteArgs(raw(resched)); prob != nil || a.reschedule == nil || a.book != nil {
		t.Fatalf("reschedule args = %+v, %v", a, prob)
	}
	cases := map[string]string{
		"no operation":                   `{"idempotencyKey":"k",` + writeWindow + `}`,
		"unknown operation":              `{"operation":"cancel","idempotencyKey":"k"}`,
		"operation in upper case":        `{"operation":"Book","idempotencyKey":"k"}`,
		"misspelled argument on book":    strings.Replace(book, "carrier", "carier", 1),
		"snake_case on book":             strings.Replace(book, "doorCode", "door_code", 1),
		"reschedule field on book":       strings.Replace(book, `"doorCode"`, `"appointmentId":"appt-1","doorCode"`, 1),
		"expectedVersion on book":        strings.Replace(book, `"doorCode"`, `"expectedVersion":2,"doorCode"`, 1),
		"book field on reschedule":       strings.Replace(resched, `"appointmentId"`, `"carrier":"ACME","appointmentId"`, 1),
		"asnNumbers on reschedule":       strings.Replace(resched, `"appointmentId"`, `"asnNumbers":["A"],"appointmentId"`, 1),
		"misspelled attribution":         strings.Replace(book, `"idempotencyKey":"k"`, `"idempotencyKey":"k","approvedby2":"x"`, 1),
		"trailing data after the object": book + ` 1`,
		"operation is not a string":      `{"operation":1}`,
		"cancel-only field (reason)":     strings.Replace(resched, `"appointmentId"`, `"reason":"SITE_REQUEST","appointmentId"`, 1),
		"eta field":                      strings.Replace(resched, `"appointmentId"`, `"etaAt":"2030-01-07T08:00:00Z","appointmentId"`, 1),
	}
	for name, args := range cases {
		_, prob := parseWriteArgs(raw(args))
		if prob == nil || prob.Status != 400 || prob.Type != problemBaseURI+"invalid-argument" {
			t.Errorf("%s: problem = %+v, want a 400 invalid-argument", name, prob)
		}
	}
}

func TestWriteArgsNameTheOperationInTheirRefusal(t *testing.T) {
	_, prob := parseWriteArgs(raw(`{"operation":"book","appointmentId":"appt-1"}`))
	if prob == nil || !strings.Contains(prob.Detail, `"book"`) || !strings.Contains(prob.Detail, "appointmentId") {
		t.Fatalf("problem = %+v, want the operation and the offending name", prob)
	}
}

func TestWriteArgsCommandsTimestamps(t *testing.T) {
	_, prob := parseWriteArgs(raw(`{"operation":"book","idempotencyKey":"k","windowStart":"soon","windowEnd":"2030-01-07T09:00:00Z"}`))
	if prob != nil {
		t.Fatalf("timestamp validation belongs to the command builders, args parse: %+v", prob)
	}
	args, _ := parseWriteArgs(raw(`{"operation":"book","idempotencyKey":"k","windowStart":"soon","windowEnd":"2030-01-07T09:00:00Z"}`))
	if _, err := args.book.command(); err == nil || !strings.Contains(err.Error(), "windowStart") {
		t.Fatalf("command error = %v, want windowStart named", err)
	}
	if _, err := (&rescheduleArgs{}).command(); err == nil || !strings.Contains(err.Error(), "appointmentId") {
		t.Fatalf("command error = %v, want appointmentId named", err)
	}
	if _, err := (&rescheduleArgs{AppointmentID: "a", ExpectedVersion: -1, WindowStart: "2030-01-07T08:00:00Z", WindowEnd: "2030-01-07T09:00:00Z"}).command(); err == nil || !strings.Contains(err.Error(), "expectedVersion") {
		t.Fatalf("command error = %v, want expectedVersion named", err)
	}
}

package clinics

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestParsePatientBookingsQueryAndDecodeBatchCancel(t *testing.T) {
	queryCases := []struct {
		name    string
		target  string
		wantErr bool
	}{
		{name: "valid q", target: "/bookings/patient-bookings?q=34123456", wantErr: false},
		{name: "valid bookingId", target: "/bookings/patient-bookings?bookingId=99", wantErr: false},
		{name: "valid limit", target: "/bookings/patient-bookings?q=ana&limit=5", wantErr: false},
		{name: "missing both", target: "/bookings/patient-bookings", wantErr: true},
		{name: "both present", target: "/bookings/patient-bookings?q=ana&bookingId=1", wantErr: true},
		{name: "too short", target: "/bookings/patient-bookings?q=a", wantErr: true},
		{name: "limit too high", target: "/bookings/patient-bookings?q=ana&limit=25", wantErr: true},
		{name: "unknown param", target: "/bookings/patient-bookings?q=ana&foo=bar", wantErr: true},
	}
	for _, tc := range queryCases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.target, nil)
			_, err := parsePatientBookingsQuery(r)
			if (err != nil) != tc.wantErr {
				t.Fatalf("parsePatientBookingsQuery(%q) err=%v wantErr=%v", tc.target, err, tc.wantErr)
			}
		})
	}

	batchCases := []struct {
		name    string
		key     string
		body    string
		wantErr bool
	}{
		{
			name:    "valid batch",
			key:     "batch-cancel-valid-key-0001",
			body:    `{"items":[{"id":"1","expectedVersion":"1"},{"id":"2","expectedVersion":"3"}],"reason":"Cierre del consultorio."}`,
			wantErr: false,
		},
		{
			name:    "missing key",
			key:     "",
			body:    `{"items":[{"id":"1","expectedVersion":"1"}],"reason":"Motivo"}`,
			wantErr: true,
		},
		{
			name:    "empty items",
			key:     "batch-cancel-valid-key-0002",
			body:    `{"items":[],"reason":"Motivo"}`,
			wantErr: true,
		},
		{
			name:    "duplicate ids",
			key:     "batch-cancel-valid-key-0003",
			body:    `{"items":[{"id":"1","expectedVersion":"1"},{"id":"1","expectedVersion":"1"}],"reason":"Motivo"}`,
			wantErr: true,
		},
		{
			name:    "blank reason",
			key:     "batch-cancel-valid-key-0004",
			body:    `{"items":[{"id":"1","expectedVersion":"1"}],"reason":"   "}`,
			wantErr: true,
		},
		{
			name:    "unknown field",
			key:     "batch-cancel-valid-key-0005",
			body:    `{"items":[{"id":"1","expectedVersion":"1"}],"reason":"Motivo","extra":true}`,
			wantErr: true,
		},
	}
	for _, tc := range batchCases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/doctorchart/bookings/batch-cancel", strings.NewReader(tc.body))
			if tc.key != "" {
				r.Header.Set("Idempotency-Key", tc.key)
			}
			w := httptest.NewRecorder()
			_, _, _, err := decodeBatchCancel(w, r)
			if (err != nil) != tc.wantErr {
				t.Fatalf("decodeBatchCancel(%s) err=%v wantErr=%v", tc.name, err, tc.wantErr)
			}
		})
	}
}

func TestPatientBookingsSearchStatsAndBatchCancel(t *testing.T) {
	f, c, start := bookingFixture(t)
	createManual := func(slot time.Time, contactName, phone, attendeeName, dni, email string) Booking {
		t.Helper()
		payload := map[string]any{
			"clinicId":     c.ID,
			"start":        slot.Format(time.RFC3339Nano),
			"contactName":  contactName,
			"contactPhone": phone,
			"attendeeName": attendeeName,
			"portal": map[string]any{
				"document":    dni,
				"email":       email,
				"formVersion": "0",
				"answers":     map[string]string{},
			},
		}
		w := bookingRequestFixture(f, "POST", "/bookings", owner, newBookingKey(), jsonString(payload))
		assertCode(t, w, 201, "")
		return booked(t, w)
	}

	b1 := createManual(start, "Sofía Méndez", "11 5555-0001", "Sofía Méndez", "35111222", "sofia@example.test")
	b2 := createManual(start.Add(30*time.Minute), "Sofía Méndez", "11 5555-0001", "Sofía Méndez", "35111222", "sofia@example.test")
	b3 := createManual(start.Add(60*time.Minute), "Sofía Méndez", "11 5555-0001", "Sofía Méndez", "35111222", "sofia@example.test")
	// Mark b3 as NO_SHOW to verify stats breakdown.
	wStatus := bookingRequestFixture(f, "PATCH", "/bookings/"+b3.ID+"/status", owner, newBookingKey(), `{"expectedVersion":"1","status":"NO_SHOW"}`)
	assertCode(t, wStatus, 200, "")

	// Search by DNI returns candidate with upcomingCount=2 and totalCount=3.
	w := f.request("GET", "/bookings/patient-bookings?q="+url.QueryEscape("35.111.222"), owner, "")
	assertCode(t, w, 200, "")
	var searchResp struct {
		Patients []PatientBookingCandidate `json:"patients"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &searchResp); err != nil {
		t.Fatal(err)
	}
	if len(searchResp.Patients) != 1 || searchResp.Patients[0].TotalCount != 3 || searchResp.Patients[0].UpcomingCount != 2 {
		t.Fatalf("unexpected search response: %+v", searchResp.Patients)
	}

	// Detail by bookingId returns exact stats and lists.
	w = f.request("GET", "/bookings/patient-bookings?bookingId="+b1.ID, owner, "")
	assertCode(t, w, 200, "")
	var detailResp struct {
		Patient  PatientBookingCandidate `json:"patient"`
		Stats    PatientBookingStats     `json:"stats"`
		Upcoming []Booking               `json:"upcoming"`
		Recent   []Booking               `json:"recent"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &detailResp); err != nil {
		t.Fatal(err)
	}
	if detailResp.Stats.Total != 3 || detailResp.Stats.Upcoming != 2 || detailResp.Stats.NoShow != 1 || detailResp.Stats.Cancelled != 0 {
		t.Fatalf("unexpected stats: %+v", detailResp.Stats)
	}
	if len(detailResp.Upcoming) != 2 || len(detailResp.Recent) != 1 {
		t.Fatalf("unexpected lists upcoming=%d recent=%d", len(detailResp.Upcoming), len(detailResp.Recent))
	}

	// Batch cancel b1 and b2 atomically.
	key := newBookingKey()
	batchBody := jsonString(map[string]any{
		"items": []map[string]string{
			{"id": b1.ID, "expectedVersion": b1.Version},
			{"id": b2.ID, "expectedVersion": b2.Version},
		},
		"reason": "Reorganización de agenda.",
	})
	wCancel := bookingRequestFixture(f, "POST", "/bookings/batch-cancel", owner, key, batchBody)
	assertCode(t, wCancel, 200, "")
	// Idempotent replay returns identical 200 response.
	wReplay := bookingRequestFixture(f, "POST", "/bookings/batch-cancel", owner, key, batchBody)
	assertCode(t, wReplay, 200, "")
	if wReplay.Body.String() != wCancel.Body.String() {
		t.Fatalf("batch-cancel replay mismatch")
	}

	// Verify updated stats after batch cancellation.
	w = f.request("GET", "/bookings/patient-bookings?bookingId="+b1.ID, owner, "")
	assertCode(t, w, 200, "")
	if err := json.Unmarshal(w.Body.Bytes(), &detailResp); err != nil {
		t.Fatal(err)
	}
	if detailResp.Stats.Upcoming != 0 || detailResp.Stats.Cancelled != 2 || detailResp.Stats.NoShow != 1 {
		t.Fatalf("stats after batch cancel: %+v", detailResp.Stats)
	}
}

func TestStaffPatientBookingsAndBatchCancelPermissionsAndScope(t *testing.T) {
	f, c1, start := staffFixture(t)
	c2 := scheduleClinicFixture(t, f)
	assertCode(t, f.request("PATCH", "/clinics/"+c2.ID, owner, `{"expectedVersion":"0","timezone":"UTC"}`), 200, "")
	weekday := (int(start.Weekday())+6)%7 + 1
	assertCode(t, f.request("PUT", "/clinics/"+c2.ID+"/schedule", owner, scheduleBody("0", weekday, "14:00", "17:00")), 200, "")

	b1 := booked(t, bookingRequestFixture(f, "POST", "/bookings", owner, newBookingKey(), fmt.Sprintf(
		`{"clinicId":%q,"start":%q,"contactName":"Lucía Vera","contactPhone":"11 4000-1111","attendeeName":"Lucía Vera","portal":{"document":"29111222","email":"lucia@example.test","formVersion":"0","answers":{}}}`,
		c1.ID, start.Format(time.RFC3339Nano),
	)))
	c2Start := time.Date(start.Year(), start.Month(), start.Day(), 14, 0, 0, 0, time.UTC)
	b2 := booked(t, bookingRequestFixture(f, "POST", "/bookings", owner, newBookingKey(), fmt.Sprintf(
		`{"clinicId":%q,"start":%q,"contactName":"Lucía Vera","contactPhone":"11 4000-1111","attendeeName":"Lucía Vera","portal":{"document":"29111222","email":"lucia@example.test","formVersion":"0","answers":{}}}`,
		c2.ID, c2Start.Format(time.RFC3339Nano),
	)))

	accessID, code := staffInvite(t, f, owner, c1, []string{"view"})
	client := staffActivateTest(t, f, code)
	base := "/owners/" + owner

	// View-only secretary can search patient bookings ONLY in assigned clinic c1.
	w := staffReq(f, client, "GET", base+"/clinics/"+c1.ID+"/patient-bookings?q=29111222", nil)
	assertCode(t, w, 200, "")
	if strings.Contains(w.Body.String(), b2.ID) || !strings.Contains(w.Body.String(), b1.ID) {
		t.Fatalf("staff patient-bookings leaked unassigned clinic or missed assigned booking: %s", w.Body.String())
	}

	// Without "cancel" permission, batch-cancel is forbidden.
	cancelPayload := map[string]any{
		"items":  []map[string]string{{"id": b1.ID, "expectedVersion": b1.Version}},
		"reason": "Cierre imprevisto.",
	}
	assertCode(t, staffReq(f, client, "POST", base+"/bookings/batch-cancel", cancelPayload, newBookingKey()), 403, "STAFF_FORBIDDEN")

	// Grant "cancel" permission on c1 only.
	assertCode(t, f.request("PATCH", "/secretaries/"+accessID, owner, jsonString(map[string]any{
		"expectedVersion": "2",
		"name":            "Secretaria ensayo",
		"clinicIds":       []string{c1.ID},
		"permissions":     []string{"view", "cancel"},
		"active":          true,
	})), 200, "")

	// Trying to batch-cancel including unassigned c2 booking must fail atomically (404 CLINIC_NOT_FOUND) and leave b1 untouched.
	mixedPayload := map[string]any{
		"items": []map[string]string{
			{"id": b1.ID, "expectedVersion": b1.Version},
			{"id": b2.ID, "expectedVersion": b2.Version},
		},
		"reason": "Cierre imprevisto.",
	}
	assertCode(t, staffReq(f, client, "POST", base+"/bookings/batch-cancel", mixedPayload, newBookingKey()), 404, "CLINIC_NOT_FOUND")

	// Valid batch-cancel on c1 succeeds.
	assertCode(t, staffReq(f, client, "POST", base+"/bookings/batch-cancel", cancelPayload, newBookingKey()), 200, "")
}

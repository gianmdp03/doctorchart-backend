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

func decodeContactSuggestions(t *testing.T, w *httptest.ResponseRecorder) []BookingContactSuggestion {
	t.Helper()
	var body struct {
		Items []BookingContactSuggestion `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal suggestions: %v body=%s", err, w.Body.String())
	}
	if body.Items == nil {
		t.Fatalf("items should be JSON array, not null: %s", w.Body.String())
	}
	return body.Items
}

func TestParseBookingContactQuery(t *testing.T) {
	cases := []struct {
		name    string
		target  string
		wantErr bool
	}{
		{name: "valid query", target: "/bookings/contacts?q=34123456", wantErr: false},
		{name: "valid query with limit", target: "/bookings/contacts?q=G%C3%B3mez&limit=5", wantErr: false},
		{name: "valid bookingId", target: "/bookings/contacts?bookingId=42", wantErr: false},
		{name: "missing both", target: "/bookings/contacts", wantErr: true},
		{name: "both provided", target: "/bookings/contacts?q=34123&bookingId=42", wantErr: true},
		{name: "too short query", target: "/bookings/contacts?q=a", wantErr: true},
		{name: "unknown param", target: "/bookings/contacts?q=ana&extra=1", wantErr: true},
		{name: "limit out of bounds", target: "/bookings/contacts?q=ana&limit=20", wantErr: true},
		{name: "invalid bookingId", target: "/bookings/contacts?bookingId=abc", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.target, nil)
			_, err := parseBookingContactQuery(r)
			if (err != nil) != tc.wantErr {
				t.Fatalf("parseBookingContactQuery(%q) err=%v wantErr=%v", tc.target, err, tc.wantErr)
			}
		})
	}
}

func TestBookingContactHelpers(t *testing.T) {
	if got := foldSearchText("María Álvares-Ñandú"); got != "maria alvares-nandu" {
		t.Fatalf("foldSearchText = %q", got)
	}
	if got := extractDigits("34.123.456"); got != "34123456" {
		t.Fatalf("extractDigits(DNI) = %q", got)
	}
	if got := extractDigits("+54 9 11 5555-1234"); got != "5491155551234" {
		t.Fatalf("extractDigits(phone) = %q", got)
	}
	if got := escapeLike(`50%_a\b`); got != `50\%\_a\\b` {
		t.Fatalf("escapeLike = %q", got)
	}
	tokens := searchTokens("  María   Gómez  uno dos tres ")
	if len(tokens) != maxBookingContactTokens || tokens[0] != "%maria%" || tokens[1] != "%gomez%" {
		t.Fatalf("searchTokens = %#v", tokens)
	}
}

func TestBookingContactsSearchDeduplicatesAndRespectsBoundaries(t *testing.T) {
	f, c, start := bookingFixture(t)
	// Configure an administrative question so portal answers are persisted.
	assertCode(t, f.request("PUT", "/booking-publication", owner, jsonString(map[string]any{
		"expectedVersion": "0",
		"name":            "Dra. Prueba",
		"description":     "Agenda de prueba",
		"published":       true,
		"clinics":         []map[string]any{{"clinicId": c.ID, "enabled": true, "address": "Av. Test 100"}},
		"questions":       []map[string]any{{"key": "obra_social", "label": "Obra social", "required": false}},
	})), 200, "")

	createManual := func(slot time.Time, contactName, phone, attendeeName, dni, email, obraSocial string) Booking {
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
				"formVersion": "1",
				"answers":     map[string]string{"obra_social": obraSocial},
			},
		}
		w := bookingRequestFixture(f, "POST", "/bookings", owner, newBookingKey(), jsonString(payload))
		assertCode(t, w, 201, "")
		return booked(t, w)
	}

	// Older booking for María Gómez.
	first := createManual(start, "María Gómez", "11 5555-1111", "María Gómez", "34123456", "viejo@example.test", "OSDE 210")
	// Newer booking for the same DNI and attendee with updated phone/email/obra social.
	latestSelf := createManual(start.Add(30*time.Minute), "María Gómez", "11 5555-2222", "María Gómez", "34123456", "maria.nueva@example.test", "Swiss Medical")
	// Same DNI (mother) booking for her son Lucas Gómez: should appear as a distinct entry.
	son := createManual(start.Add(60*time.Minute), "María Gómez", "11 5555-2222", "Lucas Gómez", "34123456", "maria.nueva@example.test", "Swiss Medical")
	// Different patient with similar DNI prefix.
	_ = createManual(start.Add(90*time.Minute), "Pedro Álvares", "351 444-8888", "Pedro Álvares", "34129999", "pedro@example.test", "Galeno")

	// 1. Search by DNI with dots: exact DNI matches first, deduplicated to latest per attendee.
	w := f.request("GET", "/bookings/contacts?q="+url.QueryEscape("34.123.456"), owner, "")
	assertCode(t, w, 200, "")
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if strings.Contains(w.Body.String(), `"patientId"`) {
		t.Fatalf("response exposed patientId: %s", w.Body.String())
	}
	items := decodeContactSuggestions(t, w)
	if len(items) != 2 {
		t.Fatalf("expected 2 deduplicated entries (mother + son), got %d: %+v", len(items), items)
	}
	// Son was created later, self is the updated version (not first).
	if items[0].BookingID != son.ID || !items[0].DifferentPerson || items[0].AttendeeName != "Lucas Gómez" {
		t.Fatalf("unexpected first suggestion: %+v", items[0])
	}
	if items[1].BookingID != latestSelf.ID || items[1].BookingID == first.ID {
		t.Fatalf("expected latest booking %s, got %+v", latestSelf.ID, items[1])
	}
	if items[1].DifferentPerson || items[1].Email != "maria.nueva@example.test" || items[1].Answers["obra_social"] != "Swiss Medical" || items[1].ContactPhone != "+5491155552222" {
		t.Fatalf("expected latest contact fields, got %+v", items[1])
	}

	// 2. Accent-insensitive search by surname.
	w = f.request("GET", "/bookings/contacts?q="+url.QueryEscape("alvares"), owner, "")
	assertCode(t, w, 200, "")
	items = decodeContactSuggestions(t, w)
	if len(items) != 1 || items[0].Document != "34129999" {
		t.Fatalf("accent-insensitive search failed: %+v", items)
	}

	// 3. Phone search ignoring formatting.
	w = f.request("GET", "/bookings/contacts?q="+url.QueryEscape("444-8888"), owner, "")
	assertCode(t, w, 200, "")
	items = decodeContactSuggestions(t, w)
	if len(items) != 1 || items[0].ContactName != "Pedro Álvares" {
		t.Fatalf("phone search failed: %+v", items)
	}

	// 4. Exact lookup by bookingId for "Nuevo turno para este paciente".
	w = f.request("GET", "/bookings/contacts?bookingId="+son.ID, owner, "")
	assertCode(t, w, 200, "")
	items = decodeContactSuggestions(t, w)
	if len(items) != 1 || items[0].BookingID != son.ID || items[0].Document != "34123456" || items[0].Answers["obra_social"] != "Swiss Medical" {
		t.Fatalf("bookingId lookup failed: %+v", items)
	}

	// 5. Cross-workspace isolation: another doctor cannot see owner's contacts.
	w = f.request("GET", "/bookings/contacts?q=34123456", other, "")
	if w.Code == 200 {
		if got := decodeContactSuggestions(t, w); len(got) != 0 {
			t.Fatalf("other doctor saw owner contacts: %+v", got)
		}
	}
	w = f.request("GET", "/bookings/contacts?bookingId="+son.ID, other, "")
	if w.Code != 404 && w.Code != 409 {
		t.Fatalf("other doctor bookingId lookup status = %d body=%s", w.Code, w.Body.String())
	}

	// 6. LIKE wildcard characters are escaped safely.
	w = f.request("GET", "/bookings/contacts?q="+url.QueryEscape("%%__"), owner, "")
	assertCode(t, w, 200, "")
	if got := decodeContactSuggestions(t, w); len(got) != 0 {
		t.Fatalf("wildcard characters matched rows: %+v", got)
	}
}

func TestStaffBookingContactsEnforcesCreatePermissionAndClinicScope(t *testing.T) {
	f, c1, start := staffFixture(t)
	// Create a second clinic for the same doctor that the secretary is NOT assigned to.
	c2 := scheduleClinicFixture(t, f)
	assertCode(t, f.request("PATCH", "/clinics/"+c2.ID, owner, `{"expectedVersion":"0","timezone":"UTC"}`), 200, "")
	weekday := (int(start.Weekday())+6)%7 + 1
	assertCode(t, f.request("PUT", "/clinics/"+c2.ID+"/schedule", owner, scheduleBody("0", weekday, "14:00", "17:00")), 200, "")

	// Booking in clinic 1 (assigned) and booking in clinic 2 (unassigned).
	b1 := booked(t, bookingRequestFixture(f, "POST", "/bookings", owner, newBookingKey(), fmt.Sprintf(
		`{"clinicId":%q,"start":%q,"contactName":"Laura Díaz","contactPhone":"11 4000-1111","attendeeName":"Laura Díaz","portal":{"document":"28111222","email":"laura@example.test","formVersion":"0","answers":{}}}`,
		c1.ID, start.Format(time.RFC3339Nano),
	)))
	c2Start := time.Date(start.Year(), start.Month(), start.Day(), 14, 0, 0, 0, time.UTC)
	b2 := booked(t, bookingRequestFixture(f, "POST", "/bookings", owner, newBookingKey(), fmt.Sprintf(
		`{"clinicId":%q,"start":%q,"contactName":"Laura Díaz Privada","contactPhone":"11 4000-2222","attendeeName":"Laura Díaz Privada","portal":{"document":"28111222","email":"privada@example.test","formVersion":"0","answers":{}}}`,
		c2.ID, c2Start.Format(time.RFC3339Nano),
	)))

	// Secretary with view + create on clinic 1 only.
	accessID, code := staffInvite(t, f, owner, c1, []string{"view", "create"})
	client := staffActivateTest(t, f, code)
	base := "/owners/" + owner

	// Can search in clinic 1 and ONLY sees clinic 1 bookings.
	w := staffReq(f, client, "GET", base+"/clinics/"+c1.ID+"/booking-contacts?q=28111222", nil)
	assertCode(t, w, 200, "")
	items := decodeContactSuggestions(t, w)
	if len(items) != 1 || items[0].BookingID != b1.ID || items[0].Email != "laura@example.test" {
		t.Fatalf("staff search leaked or missed bookings: %+v", items)
	}

	// Can lookup clinic 1 booking by bookingId, but NOT clinic 2 booking.
	w = staffReq(f, client, "GET", base+"/clinics/"+c1.ID+"/booking-contacts?bookingId="+b1.ID, nil)
	assertCode(t, w, 200, "")
	if got := decodeContactSuggestions(t, w); len(got) != 1 || got[0].BookingID != b1.ID {
		t.Fatalf("staff bookingId lookup failed: %+v", got)
	}
	assertCode(t, staffReq(f, client, "GET", base+"/clinics/"+c1.ID+"/booking-contacts?bookingId="+b2.ID, nil), 404, "BOOKING_NOT_FOUND")
	assertCode(t, staffReq(f, client, "GET", base+"/clinics/"+c2.ID+"/booking-contacts?q=28111222", nil), 404, "CLINIC_NOT_FOUND")

	// Remove "create" permission -> forbidden.
	assertCode(t, f.request("PATCH", "/secretaries/"+accessID, owner, jsonString(map[string]any{
		"expectedVersion": "2",
		"name":            "Secretaria ensayo",
		"clinicIds":       []string{c1.ID},
		"permissions":     []string{"view"},
		"active":          true,
	})), 200, "")
	assertCode(t, staffReq(f, client, "GET", base+"/clinics/"+c1.ID+"/booking-contacts?q=28111222", nil), 403, "STAFF_FORBIDDEN")
}

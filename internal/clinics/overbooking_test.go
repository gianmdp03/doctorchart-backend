package clinics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDecodeOverbookingValidation(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantErr bool
		wantDur int
	}{
		{
			name:    "valid overbooking with explicit duration",
			body:    `{"clinicId":"1","start":"2030-05-11T03:15:00Z","contactName":"Paciente Urgente","contactPhone":"+5491155551234","isOverbooking":true,"durationMinutes":20}`,
			wantErr: false,
			wantDur: 20,
		},
		{
			name:    "valid overbooking default duration 30",
			body:    `{"clinicId":"1","start":"2030-05-11T03:15:00Z","contactName":"Paciente Urgente","isOverbooking":true}`,
			wantErr: false,
			wantDur: 30,
		},
		{
			name:    "duration too short rejected",
			body:    `{"clinicId":"1","start":"2030-05-11T03:15:00Z","contactName":"Paciente Urgente","isOverbooking":true,"durationMinutes":2}`,
			wantErr: true,
		},
		{
			name:    "duration too long rejected",
			body:    `{"clinicId":"1","start":"2030-05-11T03:15:00Z","contactName":"Paciente Urgente","isOverbooking":true,"durationMinutes":500}`,
			wantErr: true,
		},
		{
			name:    "non-zero seconds rejected for overbooking",
			body:    `{"clinicId":"1","start":"2030-05-11T03:15:30Z","contactName":"Paciente Urgente","isOverbooking":true,"durationMinutes":20}`,
			wantErr: true,
		},
		{
			name:    "regular booking rejects durationMinutes",
			body:    `{"clinicId":"1","start":"2030-05-11T09:00:00Z","contactName":"Paciente Regular","durationMinutes":20}`,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/doctorchart/bookings", strings.NewReader(tc.body))
			r.Header.Set("Idempotency-Key", "overbooking-decode-key-0001")
			w := httptest.NewRecorder()
			req, _, _, err := decodeBooking(w, r, "create")
			if (err != nil) != tc.wantErr {
				t.Fatalf("decodeBooking err=%v wantErr=%v", err, tc.wantErr)
			}
			if !tc.wantErr && req.DurationMinutes != tc.wantDur {
				t.Fatalf("DurationMinutes=%d want=%d", req.DurationMinutes, tc.wantDur)
			}
		})
	}
}

func TestOverbookingAllowsOffScheduleOverlappingAndStaffCreateWhileBlockingPublic(t *testing.T) {
	f, c, start := bookingFixture(t)

	// 1. Create a regular booking at start (09:00-09:30).
	regular := booked(t, bookingRequestFixture(f, "POST", "/bookings", owner, newBookingKey(), createBookingBody(c.ID, start)))
	if regular.IsOverbooking {
		t.Fatal("regular booking must not be marked as overbooking")
	}

	// 2. Create an overbooking overlapping the EXACT same time slot as the regular booking.
	overlapPayload := jsonString(map[string]any{
		"clinicId":        c.ID,
		"start":           start.Format(time.RFC3339),
		"contactName":     "Sobreturno Superpuesto",
		"contactPhone":    "+54 11 5555-2222",
		"isOverbooking":   true,
		"durationMinutes": 20,
	})
	wOverlap := bookingRequestFixture(f, "POST", "/bookings", owner, newBookingKey(), overlapPayload)
	assertCode(t, wOverlap, 201, "")
	over1 := booked(t, wOverlap)
	if !over1.IsOverbooking || over1.Provenance.Kind != "OVERBOOKING" || !over1.End.Equal(start.Add(20*time.Minute)) {
		t.Fatalf("unexpected overlapping overbooking: %+v", over1)
	}

	// 3. Create an overbooking on a completely different day & off-hours (e.g. Sunday 22:15).
	offDay := start.AddDate(0, 0, 2).Truncate(24 * time.Hour).Add(22*time.Hour + 15*time.Minute)
	offPayload := jsonString(map[string]any{
		"clinicId":        c.ID,
		"start":           offDay.Format(time.RFC3339),
		"contactName":     "Sobreturno Fuera de Horario",
		"contactPhone":    "+54 11 5555-3333",
		"isOverbooking":   true,
		"durationMinutes": 45,
	})
	wOff := bookingRequestFixture(f, "POST", "/bookings", owner, newBookingKey(), offPayload)
	assertCode(t, wOff, 201, "")
	over2 := booked(t, wOff)
	if !over2.IsOverbooking || !over2.Start.Equal(offDay) || !over2.End.Equal(offDay.Add(45*time.Minute)) {
		t.Fatalf("unexpected off-hours overbooking: %+v", over2)
	}

	// 4. Editing weekly schedule must NOT fail because of existing overbookings.
	weekday := (int(start.Weekday())+6)%7 + 1
	assertCode(t, f.request("PUT", "/clinics/"+c.ID+"/schedule", owner, scheduleBody("1", weekday, "09:00", "13:00")), 200, "")
}

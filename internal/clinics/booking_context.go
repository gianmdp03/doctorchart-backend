package clinics

import (
	"context"
	"github.com/syntah/doctorchart-backend-go/internal/api"
	"time"
)

// Value snapshots remain comparable and do not follow mutable catalog/profile data.
type BookingSpecialty struct {
	ID   string `json:"id"`
	Code string `json:"code"`
	Name string `json:"name"`
}
type BookingClinic struct {
	Modality      string `json:"modality,omitempty"`
	Name          string `json:"name"`
	Address       string `json:"address"`
	PublicAddress string `json:"publicAddress"`
	Timezone      string `json:"timezone"`
}
type BookingProvenance struct {
	Kind            string `json:"kind"`
	BlockID         string `json:"blockId"`
	ScheduleVersion string `json:"scheduleVersion"`
	Weekday         int    `json:"weekday"`
	ExceptionID     string `json:"exceptionId"`
	From            string `json:"from"`
	Through         string `json:"through"`
	StartMinute     int    `json:"startMinute"`
	EndMinute       int    `json:"endMinute"`
	SlotMinutes     int    `json:"slotMinutes"`
	Timezone        string `json:"timezone"`
}

func bookingContextConflict() error {
	return api.Failure(409, "BOOKING_CONTEXT_MISMATCH", "El horario debe pertenecer a la especialidad del turno. Para cambiar de especialidad, cancelá y creá un turno nuevo.")
}

func resolveBookingSlot(ctx context.Context, q scheduleReader, clinic Clinic, start, now time.Time) (AvailableSlot, error) {
	agenda, err := readAgenda(ctx, q, clinic.ID)
	if err != nil {
		return AvailableSlot{}, err
	}
	if !agenda.Configured {
		return AvailableSlot{}, slotUnavailable()
	}
	loc, err := time.LoadLocation(clinic.Timezone)
	if err != nil {
		return AvailableSlot{}, err
	}
	local := start.In(loc)
	date := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	slots, err := agenda.slots(ctx, date, loc, now)
	if err != nil {
		return AvailableSlot{}, err
	}
	for _, slot := range slots {
		if slot.Start.Equal(start) && slot.blockID != "" && slot.contextID != "" {
			var ready bool
			if err = q.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM doctor_specialty_contexts WHERE id=$1 AND onboarding_completed AND definition IS NOT NULL AND ($2='IN_PERSON' OR teleconsultation_enabled))", slot.contextID, clinic.Modality).Scan(&ready); err != nil {
				return AvailableSlot{}, err
			}
			if !ready {
				return AvailableSlot{}, slotUnavailable()
			}
			return slot, nil
		}
	}
	return AvailableSlot{}, slotUnavailable()
}

func resolveOverbookingContext(ctx context.Context, q scheduleReader, workspace int64, clinic Clinic, requested string) (string, error) {
	if requested != "" {
		var id string
		err := q.QueryRow(ctx, `SELECT id::text FROM doctor_specialty_contexts
			WHERE workspace_id=$1 AND id=$2 AND onboarding_completed AND definition IS NOT NULL
			  AND ($3='IN_PERSON' OR teleconsultation_enabled)`, workspace, requested, clinic.Modality).Scan(&id)
		if err != nil {
			return "", bookingContextConflict()
		}
		return id, nil
	}
	var id string
	err := q.QueryRow(ctx, `SELECT c.id::text FROM clinic_specialty_contexts x
		JOIN doctor_specialty_contexts c ON c.id=x.specialty_context_id AND c.workspace_id=$1
		WHERE x.clinic_id=$2 AND c.onboarding_completed AND c.definition IS NOT NULL
		  AND ($3='IN_PERSON' OR c.teleconsultation_enabled)
		ORDER BY c.id LIMIT 1`, workspace, clinic.ID, clinic.Modality).Scan(&id)
	if err == nil {
		return id, nil
	}
	err = q.QueryRow(ctx, `SELECT id::text FROM doctor_specialty_contexts
		WHERE workspace_id=$1 AND onboarding_completed AND definition IS NOT NULL
		  AND ($2='IN_PERSON' OR teleconsultation_enabled)
		ORDER BY id LIMIT 1`, workspace, clinic.Modality).Scan(&id)
	if err == nil {
		return id, nil
	}
	return "", api.Failure(409, "ONBOARDING_REQUIRED", "Completá la especialidad antes de crear un sobreturno.")
}

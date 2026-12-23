package clinical

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/syntah/doctorchart-backend-go/internal/api"
)

func TestClinicalDBErrorValueTooLongIsNotVersionConflict(t *testing.T) {
	pgErr := &pgconn.PgError{
		Code:      "22001",
		TableName: "clinical_encounters",
		Message:   "value too long for type character varying(255)",
	}
	mapped := clinicalDBError(pgErr)
	var failure *api.Error
	if !errors.As(mapped, &failure) {
		t.Fatalf("expected *api.Error, got %T: %v", mapped, mapped)
	}
	if failure.Status != 400 || failure.Code != "VALUE_TOO_LONG" {
		t.Fatalf("expected 400 VALUE_TOO_LONG, got %d %s (%s)", failure.Status, failure.Code, failure.Message)
	}
}

func TestClinicalDBErrorDiseaseCheckConstraintIsInvalidFormValues(t *testing.T) {
	pgErr := &pgconn.PgError{
		Code:           "23514",
		TableName:      "clinical_encounters",
		ConstraintName: "clinical_encounters_disease_check",
	}
	mapped := clinicalDBError(pgErr)
	var failure *api.Error
	if !errors.As(mapped, &failure) {
		t.Fatalf("expected *api.Error, got %T: %v", mapped, mapped)
	}
	if failure.Status != 400 || failure.Code != "INVALID_FORM_VALUES" {
		t.Fatalf("expected 400 INVALID_FORM_VALUES, got %d %s (%s)", failure.Status, failure.Code, failure.Message)
	}
}

package clinics

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/syntah/doctorchart-backend-go/internal/api"
	"github.com/syntah/doctorchart-backend-go/internal/googlemeet"
)

const (
	defaultPatientBookingsLimit = 8
	maxPatientBookingsLimit     = 15
	maxBatchCancelItems         = 25
	maxPatientUpcomingBookings  = 50
	maxPatientRecentBookings    = 20
)

// PatientBookingCandidate represents a deduplicated patient/attendee identity
// discovered from workspace bookings for the global agenda search bar.
type PatientBookingCandidate struct {
	BookingID        string    `json:"bookingId"`
	ContactName      string    `json:"contactName"`
	ContactPhone     string    `json:"contactPhone"`
	AttendeeName     string    `json:"attendeeName"`
	DifferentPerson  bool      `json:"differentPerson"`
	Document         string    `json:"document"`
	Email            string    `json:"email"`
	UpcomingCount    int       `json:"upcomingCount"`
	TotalCount       int       `json:"totalCount"`
	LastBookingStart time.Time `json:"lastBookingStart"`
	LastClinicName   string    `json:"lastClinicName"`
}

// PatientBookingStats holds aggregate attendance and booking counts for a single patient.
type PatientBookingStats struct {
	Total            int        `json:"total"`
	Upcoming         int        `json:"upcoming"`
	Attended         int        `json:"attended"`
	NoShow           int        `json:"noShow"`
	Cancelled        int        `json:"cancelled"`
	LastBookingStart *time.Time `json:"lastBookingStart"`
}

type patientBookingIdentity struct {
	bookingID    int64
	document     string
	contactPhone string
	contactName  string
	attendeeName string
	email        string
	lastStart    time.Time
	lastClinic   string
}

type batchCancelItem struct {
	ID              string `json:"id"`
	ExpectedVersion string `json:"expectedVersion"`
}

type batchCancelRequest struct {
	Items  []batchCancelItem `json:"items"`
	Reason string            `json:"reason"`
}

func parsePatientBookingsQuery(r *http.Request) (bookingContactQuery, error) {
	q := r.URL.Query()
	for key, values := range q {
		if (key != "q" && key != "bookingId" && key != "limit") || len(values) != 1 {
			return bookingContactQuery{}, api.Invalid("Parámetros de búsqueda inválidos.")
		}
	}
	hasQ := q.Has("q")
	hasBookingID := q.Has("bookingId")
	if hasQ == hasBookingID {
		return bookingContactQuery{}, api.Invalid("Indicá un criterio de búsqueda o un turno de referencia.")
	}
	parsed := bookingContactQuery{limit: defaultPatientBookingsLimit}
	if q.Has("limit") {
		limit, err := decimal(q.Get("limit"), true)
		if err != nil || limit < 1 || limit > maxPatientBookingsLimit {
			return bookingContactQuery{}, field("limit", "INVALID_LIMIT")
		}
		parsed.limit = int(limit)
	}
	if hasBookingID {
		id, err := decimal(q.Get("bookingId"), true)
		if err != nil {
			return bookingContactQuery{}, field("bookingId", "INVALID_ID")
		}
		parsed.bookingID = id
		return parsed, nil
	}
	raw := strings.TrimSpace(q.Get("q"))
	runes := len([]rune(raw))
	if runes < 2 || runes > maxBookingContactQueryLen || strings.ContainsRune(raw, 0) {
		return bookingContactQuery{}, field("q", "INVALID_QUERY")
	}
	parsed.query = raw
	return parsed, nil
}

const patientIdentityDedupExpr = `CASE
	WHEN COALESCE(d.document, '') <> '' AND d.document_type = 'DNI' THEN
		'dni:' || d.document || '|' || lower(btrim(COALESCE(b.attendee_name, b.contact_name)))
	WHEN btrim(b.contact_phone) <> '' THEN
		'phone:' || lower(btrim(b.contact_phone)) || '|' || lower(btrim(COALESCE(b.attendee_name, b.contact_name)))
	ELSE
		'name:' || lower(btrim(b.contact_name)) || '|' || lower(btrim(COALESCE(b.attendee_name, b.contact_name)))
END`

func staffClinicScopeSQL(accessRef string) string {
	return "EXISTS (SELECT 1 FROM staff_access_clinics sac JOIN clinics c ON c.id = sac.clinic_id WHERE sac.access_id = " + accessRef + " AND sac.clinic_id = b.clinic_id AND c.workspace_id = b.workspace_id AND c.status <> 'ARCHIVED')"
}

func queryPatientBookingCandidates(
	ctx context.Context,
	q scheduleReader,
	workspace int64,
	staffAccessID string,
	params bookingContactQuery,
) ([]PatientBookingCandidate, error) {
	digits := extractDigits(params.query)
	tokens := searchTokens(params.query)

	args := []any{workspace}
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}

	scopeWhere := []string{"b.workspace_id = $1"}
	if staffAccessID != "" {
		scopeWhere = append(scopeWhere, staffClinicScopeSQL(arg(staffAccessID)))
	}

	matchers := []string{}
	if len(tokens) > 0 {
		textExpr := "lower(translate(b.contact_name || ' ' || COALESCE(b.attendee_name, '') || ' ' || COALESCE(d.email, ''), " + arg(sqlFoldFrom) + ", " + arg(sqlFoldTo) + "))"
		tokenChecks := make([]string, 0, len(tokens))
		for _, tok := range tokens {
			tokenChecks = append(tokenChecks, textExpr+" LIKE "+arg(tok)+" ESCAPE '\\'")
		}
		matchers = append(matchers, "("+strings.Join(tokenChecks, " AND ")+")")
	}
	if len(digits) >= 2 {
		matchers = append(matchers, "(d.document_type = 'DNI' AND d.document LIKE "+arg(escapeLike(digits)+"%")+" ESCAPE '\\')")
		if len(digits) >= 4 {
			matchers = append(matchers, "(d.document_type = 'DNI' AND d.document LIKE "+arg("%"+escapeLike(digits)+"%")+" ESCAPE '\\')")
		}
	}
	if len(digits) >= 3 {
		matchers = append(matchers, "(regexp_replace(b.contact_phone, '[^0-9]', '', 'g') LIKE "+arg("%"+escapeLike(digits)+"%")+" ESCAPE '\\')")
	}
	if len(matchers) == 0 {
		return []PatientBookingCandidate{}, nil
	}

	digitsExactRef := arg(digits)
	digitsPrefixRef := arg(escapeLike(digits) + "%")
	limitRef := arg(params.limit)

	scopeClause := strings.Join(scopeWhere, " AND ")
	matchClause := "(" + strings.Join(matchers, " OR ") + ")"

	query := `WITH scoped AS (
		SELECT
			` + patientIdentityDedupExpr + ` AS identity_key,
			b.id,
			b.contact_name,
			b.contact_phone,
			COALESCE(b.attendee_name, b.contact_name) AS attendee_name,
			COALESCE(CASE WHEN d.document_type = 'DNI' THEN d.document ELSE '' END, '') AS document,
			COALESCE(d.email, '') AS email,
			b.status,
			b.start_at,
			b.end_at,
			b.created_at,
			COALESCE(b.clinic_snapshot->>'name', '') AS clinic_name
		FROM bookings b
		LEFT JOIN booking_public_details d ON d.booking_id = b.id
		WHERE ` + scopeClause + `
	),
	matched_keys AS (
		SELECT DISTINCT ` + patientIdentityDedupExpr + ` AS identity_key
		FROM bookings b
		LEFT JOIN booking_public_details d ON d.booking_id = b.id
		WHERE ` + scopeClause + ` AND ` + matchClause + `
	),
	agg AS (
		SELECT
			s.identity_key,
			COUNT(*)::int AS total_count,
			COUNT(*) FILTER (WHERE s.status IN ('CONFIRMED', 'CHECKED_IN') AND s.end_at > clock_timestamp())::int AS upcoming_count
		FROM scoped s
		JOIN matched_keys mk ON mk.identity_key = s.identity_key
		GROUP BY s.identity_key
	),
	latest AS (
		SELECT DISTINCT ON (s.identity_key)
			s.identity_key,
			s.id,
			s.contact_name,
			s.contact_phone,
			s.attendee_name,
			s.document,
			s.email,
			s.start_at,
			s.created_at,
			s.clinic_name
		FROM scoped s
		JOIN matched_keys mk ON mk.identity_key = s.identity_key
		ORDER BY s.identity_key, s.created_at DESC, s.id DESC
	)
	SELECT
		l.id::text,
		l.contact_name,
		l.contact_phone,
		l.attendee_name,
		l.document,
		l.email,
		a.upcoming_count,
		a.total_count,
		l.start_at,
		l.clinic_name
	FROM latest l
	JOIN agg a ON a.identity_key = l.identity_key
	ORDER BY
		CASE
			WHEN ` + digitsExactRef + ` <> '' AND l.document = ` + digitsExactRef + ` THEN 0
			WHEN ` + digitsExactRef + ` <> '' AND l.document LIKE ` + digitsPrefixRef + ` ESCAPE '\' THEN 1
			ELSE 2
		END,
		(a.upcoming_count > 0) DESC,
		l.created_at DESC,
		l.id DESC
	LIMIT ` + limitRef

	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := []PatientBookingCandidate{}
	for rows.Next() {
		var item PatientBookingCandidate
		if err := rows.Scan(
			&item.BookingID,
			&item.ContactName,
			&item.ContactPhone,
			&item.AttendeeName,
			&item.Document,
			&item.Email,
			&item.UpcomingCount,
			&item.TotalCount,
			&item.LastBookingStart,
			&item.LastClinicName,
		); err != nil {
			return nil, err
		}
		item.DifferentPerson = !strings.EqualFold(strings.TrimSpace(item.AttendeeName), strings.TrimSpace(item.ContactName))
		item.LastBookingStart = item.LastBookingStart.UTC()
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

func queryPatientBookingDetail(
	ctx context.Context,
	q scheduleReader,
	workspace int64,
	staffAccessID string,
	bookingID int64,
) (PatientBookingCandidate, PatientBookingStats, []Booking, []Booking, error) {
	refArgs := []any{workspace, bookingID}
	refSQL := `SELECT
		b.id,
		COALESCE(CASE WHEN d.document_type = 'DNI' THEN d.document ELSE '' END, ''),
		b.contact_phone,
		b.contact_name,
		COALESCE(b.attendee_name, b.contact_name),
		COALESCE(d.email, ''),
		b.start_at,
		COALESCE(b.clinic_snapshot->>'name', '')
	FROM bookings b
	LEFT JOIN booking_public_details d ON d.booking_id = b.id
	WHERE b.workspace_id = $1 AND b.id = $2`
	if staffAccessID != "" {
		refArgs = append(refArgs, staffAccessID)
		refSQL += " AND " + staffClinicScopeSQL("$3")
	}

	var id patientBookingIdentity
	err := q.QueryRow(ctx, refSQL, refArgs...).Scan(
		&id.bookingID,
		&id.document,
		&id.contactPhone,
		&id.contactName,
		&id.attendeeName,
		&id.email,
		&id.lastStart,
		&id.lastClinic,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return PatientBookingCandidate{}, PatientBookingStats{}, nil, nil, bookingMissing()
	}
	if err != nil {
		return PatientBookingCandidate{}, PatientBookingStats{}, nil, nil, err
	}

	args := []any{workspace}
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	where := []string{"b.workspace_id = $1"}
	if staffAccessID != "" {
		where = append(where, staffClinicScopeSQL(arg(staffAccessID)))
	}

	attendeeExpr := "lower(btrim(COALESCE(b.attendee_name, b.contact_name)))"
	attendeeVal := strings.ToLower(strings.TrimSpace(id.attendeeName))
	switch {
	case strings.TrimSpace(id.document) != "":
		where = append(where, "d.document_type = 'DNI' AND d.document = "+arg(strings.TrimSpace(id.document))+" AND "+attendeeExpr+" = "+arg(attendeeVal))
	case strings.TrimSpace(id.contactPhone) != "":
		where = append(where, "lower(btrim(b.contact_phone)) = "+arg(strings.ToLower(strings.TrimSpace(id.contactPhone)))+" AND "+attendeeExpr+" = "+arg(attendeeVal))
	default:
		where = append(where, "lower(btrim(b.contact_name)) = "+arg(strings.ToLower(strings.TrimSpace(id.contactName)))+" AND "+attendeeExpr+" = "+arg(attendeeVal))
	}
	whereSQL := strings.Join(where, " AND ")

	var stats PatientBookingStats
	var lastPast, lastAny *time.Time
	statsSQL := `SELECT
		COUNT(*)::int,
		COUNT(*) FILTER (WHERE b.status IN ('CONFIRMED', 'CHECKED_IN') AND b.end_at > clock_timestamp())::int,
		COUNT(*) FILTER (WHERE b.status IN ('COMPLETED', 'CHECKED_IN'))::int,
		COUNT(*) FILTER (WHERE b.status = 'NO_SHOW')::int,
		COUNT(*) FILTER (WHERE b.status = 'CANCELLED')::int,
		MAX(b.start_at) FILTER (WHERE b.start_at <= clock_timestamp()),
		MAX(b.start_at)
	FROM bookings b
	LEFT JOIN booking_public_details d ON d.booking_id = b.id
	WHERE ` + whereSQL
	if err = q.QueryRow(ctx, statsSQL, args...).Scan(
		&stats.Total,
		&stats.Upcoming,
		&stats.Attended,
		&stats.NoShow,
		&stats.Cancelled,
		&lastPast,
		&lastAny,
	); err != nil {
		return PatientBookingCandidate{}, PatientBookingStats{}, nil, nil, err
	}
	if lastPast != nil {
		t := lastPast.UTC()
		stats.LastBookingStart = &t
	} else if lastAny != nil {
		t := lastAny.UTC()
		stats.LastBookingStart = &t
	}

	upcomingSQL := `SELECT ` + bookingColumns + `
	FROM bookings b
	LEFT JOIN booking_public_details d ON d.booking_id = b.id
	WHERE ` + whereSQL + `
	  AND b.status IN ('CONFIRMED', 'CHECKED_IN')
	  AND b.end_at > clock_timestamp()
	ORDER BY b.start_at ASC, b.id ASC
	LIMIT ` + strconv.Itoa(maxPatientUpcomingBookings)
	upcomingRows, err := q.Query(ctx, upcomingSQL, args...)
	if err != nil {
		return PatientBookingCandidate{}, PatientBookingStats{}, nil, nil, err
	}
	upcoming := []Booking{}
	for upcomingRows.Next() {
		b, scanErr := scanBooking(upcomingRows)
		if scanErr != nil {
			upcomingRows.Close()
			return PatientBookingCandidate{}, PatientBookingStats{}, nil, nil, scanErr
		}
		upcoming = append(upcoming, b)
	}
	if err = upcomingRows.Err(); err != nil {
		upcomingRows.Close()
		return PatientBookingCandidate{}, PatientBookingStats{}, nil, nil, err
	}
	upcomingRows.Close()

	recentSQL := `SELECT ` + bookingColumns + `
	FROM bookings b
	LEFT JOIN booking_public_details d ON d.booking_id = b.id
	WHERE ` + whereSQL + `
	  AND NOT (b.status IN ('CONFIRMED', 'CHECKED_IN') AND b.end_at > clock_timestamp())
	ORDER BY b.start_at DESC, b.id DESC
	LIMIT ` + strconv.Itoa(maxPatientRecentBookings)
	recentRows, err := q.Query(ctx, recentSQL, args...)
	if err != nil {
		return PatientBookingCandidate{}, PatientBookingStats{}, nil, nil, err
	}
	recent := []Booking{}
	for recentRows.Next() {
		b, scanErr := scanBooking(recentRows)
		if scanErr != nil {
			recentRows.Close()
			return PatientBookingCandidate{}, PatientBookingStats{}, nil, nil, scanErr
		}
		recent = append(recent, b)
	}
	if err = recentRows.Err(); err != nil {
		recentRows.Close()
		return PatientBookingCandidate{}, PatientBookingStats{}, nil, nil, err
	}
	recentRows.Close()

	patient := PatientBookingCandidate{
		BookingID:        strconv.FormatInt(id.bookingID, 10),
		ContactName:      id.contactName,
		ContactPhone:     id.contactPhone,
		AttendeeName:     id.attendeeName,
		DifferentPerson:  !strings.EqualFold(strings.TrimSpace(id.attendeeName), strings.TrimSpace(id.contactName)),
		Document:         id.document,
		Email:            id.email,
		UpcomingCount:    stats.Upcoming,
		TotalCount:       stats.Total,
		LastBookingStart: id.lastStart.UTC(),
		LastClinicName:   id.lastClinic,
	}
	if stats.LastBookingStart != nil {
		patient.LastBookingStart = *stats.LastBookingStart
	}
	return patient, stats, upcoming, recent, nil
}

func (s *Service) patientBookings(w http.ResponseWriter, r *http.Request, user string) error {
	params, err := parsePatientBookingsQuery(r)
	if err != nil {
		return err
	}
	workspace, err := s.workspace(r.Context(), user)
	if err != nil {
		return err
	}
	tx, err := s.pool.BeginTx(r.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	w.Header().Set("Cache-Control", "no-store")
	if params.bookingID == 0 {
		patients, err := queryPatientBookingCandidates(r.Context(), tx, workspace, "", params)
		if err != nil {
			return err
		}
		api.WriteJSON(w, http.StatusOK, map[string]any{"patients": patients})
		return nil
	}
	patient, stats, upcoming, recent, err := queryPatientBookingDetail(r.Context(), tx, workspace, "", params.bookingID)
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, map[string]any{
		"patient":  patient,
		"stats":    stats,
		"upcoming": upcoming,
		"recent":   recent,
	})
	return nil
}

func (s *Service) staffPatientBookings(w http.ResponseWriter, r *http.Request) error {
	admission, err := s.staffAdmission(r, "view")
	if err != nil {
		return err
	}
	admission.clinic = r.PathValue("clinicId")
	params, err := parsePatientBookingsQuery(r)
	if err != nil {
		return err
	}
	tx, err := s.staffReadTx(r, admission)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	var workspace int64
	if err = tx.QueryRow(r.Context(), "SELECT id FROM doctor_workspaces WHERE user_id=$1", admission.owner).Scan(&workspace); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return api.Failure(409, "ONBOARDING_REQUIRED", "Completá la configuración del médico.")
		}
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	if params.bookingID == 0 {
		patients, err := queryPatientBookingCandidates(r.Context(), tx, workspace, admission.access, params)
		if err != nil {
			return err
		}
		api.WriteJSON(w, http.StatusOK, map[string]any{"patients": patients})
		return nil
	}
	patient, stats, upcoming, recent, err := queryPatientBookingDetail(r.Context(), tx, workspace, admission.access, params.bookingID)
	if err != nil {
		return err
	}
	mapStaffList := func(list []Booking) ([]map[string]any, error) {
		out := make([]map[string]any, 0, len(list))
		for _, item := range list {
			raw, mErr := json.Marshal(item)
			if mErr != nil {
				return nil, mErr
			}
			doc, dErr := staffBookingDocument(raw)
			if dErr != nil {
				return nil, dErr
			}
			out = append(out, doc)
		}
		return out, nil
	}
	staffUpcoming, err := mapStaffList(upcoming)
	if err != nil {
		return err
	}
	staffRecent, err := mapStaffList(recent)
	if err != nil {
		return err
	}
	api.WriteJSON(w, http.StatusOK, map[string]any{
		"patient":  patient,
		"stats":    stats,
		"upcoming": staffUpcoming,
		"recent":   staffRecent,
	})
	return nil
}

func decodeBatchCancel(w http.ResponseWriter, r *http.Request) (batchCancelRequest, string, string, error) {
	key := r.Header.Get("Idempotency-Key")
	if len(r.Header.Values("Idempotency-Key")) != 1 || !idempotencyPattern.MatchString(key) {
		return batchCancelRequest{}, "", "", field("Idempotency-Key", "INVALID_KEY")
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	body, err := api.Decode(w, r)
	if err != nil {
		return batchCancelRequest{}, "", "", err
	}
	if err = api.Only(body, "items", "reason"); err != nil {
		return batchCancelRequest{}, "", "", err
	}
	if body["items"] == nil {
		return batchCancelRequest{}, "", "", field("items", "REQUIRED")
	}
	if body["reason"] == nil {
		return batchCancelRequest{}, "", "", field("reason", "REQUIRED")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return batchCancelRequest{}, "", "", err
	}
	var req batchCancelRequest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&req); err != nil {
		return batchCancelRequest{}, "", "", api.Invalid("Revisá los datos de la cancelación múltiple.")
	}
	if len(req.Items) < 1 || len(req.Items) > maxBatchCancelItems {
		return batchCancelRequest{}, "", "", field("items", "INVALID_LENGTH")
	}
	seen := make(map[string]struct{}, len(req.Items))
	for _, item := range req.Items {
		if _, err := decimal(item.ID, true); err != nil {
			return batchCancelRequest{}, "", "", field("items.id", "INVALID_ID")
		}
		if _, err := decimal(item.ExpectedVersion, false); err != nil {
			return batchCancelRequest{}, "", "", field("items.expectedVersion", "INVALID_VERSION")
		}
		if _, dup := seen[item.ID]; dup {
			return batchCancelRequest{}, "", "", field("items.id", "DUPLICATE_ID")
		}
		seen[item.ID] = struct{}{}
	}
	reasonPtr, err := bookingReason(&req.Reason)
	if err != nil || reasonPtr == nil {
		return batchCancelRequest{}, "", "", err
	}
	req.Reason = *reasonPtr
	hash := fmt.Sprintf("%x", sha256.Sum256(append([]byte(r.Method+"\n"+r.URL.Path+"\n"), raw...)))
	return req, key, hash, nil
}

func (s *Service) batchCancelBookings(w http.ResponseWriter, r *http.Request, user string) error {
	req, key, hash, err := decodeBatchCancel(w, r)
	if err != nil {
		return err
	}
	return s.applyBatchCancel(w, r, user, req, key, hash)
}

func (s *Service) staffBatchCancelBookings(w http.ResponseWriter, r *http.Request) error {
	admission, err := s.staffAdmission(r, "cancel")
	if err != nil {
		return err
	}
	req, key, hash, err := decodeBatchCancel(w, r)
	if err != nil {
		return err
	}
	key = "staff:" + staffHash(admission.session.ID+":"+admission.access+":"+key)
	r = r.WithContext(context.WithValue(r.Context(), staffKey{}, admission))
	return s.applyBatchCancel(w, r, admission.owner, req, key, hash)
}

func (s *Service) applyBatchCancel(w http.ResponseWriter, r *http.Request, user string, req batchCancelRequest, key, hash string) error {
	workspace, err := s.workspace(r.Context(), user)
	if err != nil {
		return err
	}
	staff := staffFrom(r.Context())
	if staff == nil {
		status, response, replayErr := replayBooking(r.Context(), s.pool, workspace, key, hash)
		if replayErr != nil {
			return replayErr
		}
		if status != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write(response)
			return nil
		}
	}
	rights := s.rights
	if staff != nil {
		rights = s.staffRights
	}
	snapshot, err := rights.Resolve(r.Context(), user)
	if err != nil {
		return unavailable()
	}
	ctx := r.Context()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(clean)
	}()
	if _, err = tx.Exec(ctx, "SET LOCAL lock_timeout='5s'; SET LOCAL statement_timeout='10s'"); err != nil {
		return err
	}
	if err = rights.Fence(ctx, tx, snapshot); err != nil {
		return unavailable()
	}
	if err = tx.QueryRow(ctx, "SELECT id FROM doctor_workspaces WHERE id=$1 AND user_id=$2 FOR UPDATE", workspace, user).Scan(&workspace); err != nil {
		return err
	}
	if staff != nil {
		if err = staff.check(ctx, tx, workspace, snapshot, Booking{}, bookingRequest{Status: "CANCELLED"}); err != nil {
			return err
		}
	}
	status, response, err := replayBooking(ctx, tx, workspace, key, hash)
	if err != nil {
		return err
	}
	if status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(response)
		return nil
	}
	if err = rights.Fence(ctx, tx, snapshot); err != nil {
		return unavailable()
	}
	if !snapshot.ClinicManagement {
		return api.Failure(403, "CLINIC_MANAGEMENT_DISABLED", "Tu cobertura no habilita la gestión de reservas.")
	}

	actor := user
	if staff != nil {
		actor = "STAFF:" + staff.session.ID
	}
	reason := req.Reason
	cancelled := make([]Booking, 0, len(req.Items))
	for _, item := range req.Items {
		previous, loadErr := ownedBooking(ctx, tx, user, item.ID)
		if loadErr != nil {
			return loadErr
		}
		if staff != nil {
			if err = staff.check(ctx, tx, workspace, snapshot, previous, bookingRequest{Status: "CANCELLED"}); err != nil {
				return err
			}
		}
		if previous.Version != item.ExpectedVersion {
			return api.Failure(409, "VERSION_CONFLICT", "Una de las reservas cambió. Recargá los turnos antes de cancelar.")
		}
		if previous.Status != "CONFIRMED" {
			return bookingState()
		}
		result, updErr := scanBooking(tx.QueryRow(ctx,
			"UPDATE bookings b SET status='CANCELLED',version=version+1,updated_at=clock_timestamp() WHERE id=$1 RETURNING "+bookingColumns,
			previous.ID,
		))
		if updErr != nil {
			return bookingDBError(updErr)
		}
		result.RescheduleResponse = ""
		if s.google != nil {
			if bid, parseErr := strconv.ParseInt(result.ID, 10, 64); parseErr == nil && bid > 0 {
				if err = googlemeet.CancelBookingMeeting(ctx, tx, bid); err != nil {
					return err
				}
				result.MeetingURL = ""
				if result.MeetingStatus != "" {
					result.MeetingStatus = googlemeet.MeetingCancelled
				}
			}
		}
		if s.notices != nil {
			if _, noticeErr := s.notices.BookingChanged(ctx, tx, result.ID, result.Version, "STATUS_CHANGED", "CANCELLED", &reason, ""); noticeErr != nil {
				return noticeErr
			}
		}
		beforeRaw, err := json.Marshal(previous)
		if err != nil {
			return err
		}
		afterRaw, err := json.Marshal(result)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx,
			"INSERT INTO booking_events(booking_id,version,kind,actor_id,before_document,after_document) VALUES($1,$2,'STATUS_CHANGED',$3,$4,$5::jsonb||jsonb_strip_nulls(jsonb_build_object('changeReason',$6::text)))",
			result.ID, result.Version, actor, json.RawMessage(beforeRaw), afterRaw, &reason,
		); err != nil {
			return err
		}
		cancelled = append(cancelled, result)
	}

	var payload any
	if staff != nil {
		docs := make([]map[string]any, 0, len(cancelled))
		for _, item := range cancelled {
			raw, err := json.Marshal(item)
			if err != nil {
				return err
			}
			doc, err := staffBookingDocument(raw)
			if err != nil {
				return err
			}
			docs = append(docs, doc)
		}
		payload = map[string]any{"cancelled": docs, "count": len(docs)}
	} else {
		payload = map[string]any{"cancelled": cancelled, "count": len(cancelled)}
	}

	response, err = json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx,
		"INSERT INTO booking_idempotency(workspace_id,key,request_sha256,booking_id,response_status,response_document) VALUES($1,$2,$3,$4,200,$5)",
		workspace, key, hash, cancelled[0].ID, response,
	); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return bookingDBError(err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(response)
	return nil
}

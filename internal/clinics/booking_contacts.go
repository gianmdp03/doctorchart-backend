package clinics

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/syntah/doctorchart-backend-go/db"
	"github.com/syntah/doctorchart-backend-go/internal/api"
)

const (
	defaultBookingContactLimit = 8
	maxBookingContactLimit     = 15
	maxBookingContactQueryLen  = 120
	maxBookingContactTokens    = 4
)

// BookingContactSuggestion holds administrative contact details reused from
// previous bookings in the same workspace without touching clinical charts.
type BookingContactSuggestion struct {
	BookingID          string            `json:"bookingId"`
	Source             string            `json:"source,omitempty"`
	RegisteredRecordID string            `json:"registeredRecordId,omitempty"`
	ContactName        string            `json:"contactName"`
	ContactPhone       string            `json:"contactPhone"`
	AttendeeName       string            `json:"attendeeName"`
	DifferentPerson    bool              `json:"differentPerson"`
	Document           string            `json:"document"`
	Email              string            `json:"email"`
	Answers            map[string]string `json:"answers"`
	LastBookingStart   time.Time         `json:"lastBookingStart"`
	LastClinicName     string            `json:"lastClinicName"`
}

type bookingContactQuery struct {
	query     string
	bookingID int64
	limit     int
}

func parseBookingContactQuery(r *http.Request) (bookingContactQuery, error) {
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
	parsed := bookingContactQuery{limit: defaultBookingContactLimit}
	if q.Has("limit") {
		limit, err := decimal(q.Get("limit"), true)
		if err != nil || limit < 1 || limit > maxBookingContactLimit {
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

const (
	sqlFoldFrom = "áéíóúüñÁÉÍÓÚÜÑàèìòùÀÈÌÒÙâêîôûÂÊÎÔÛãõÃÕçÇ"
	sqlFoldTo   = "aeiouunAEIOUUNaeiouAEIOUaeiouAEIOUaoAOcC"
)

func foldSearchRune(r rune) rune {
	switch unicode.ToLower(r) {
	case 'á', 'à', 'â', 'ã', 'ä':
		return 'a'
	case 'é', 'è', 'ê', 'ë':
		return 'e'
	case 'í', 'ì', 'î', 'ï':
		return 'i'
	case 'ó', 'ò', 'ô', 'õ', 'ö':
		return 'o'
	case 'ú', 'ù', 'û', 'ü':
		return 'u'
	case 'ñ':
		return 'n'
	case 'ç':
		return 'c'
	default:
		return unicode.ToLower(r)
	}
}

func foldSearchText(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		b.WriteRune(foldSearchRune(r))
	}
	return b.String()
}

func escapeLike(raw string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(raw)
}

func extractDigits(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func searchTokens(raw string) []string {
	fields := strings.Fields(foldSearchText(raw))
	if len(fields) > maxBookingContactTokens {
		fields = fields[:maxBookingContactTokens]
	}
	tokens := make([]string, 0, len(fields))
	for _, f := range fields {
		if f != "" {
			tokens = append(tokens, "%"+escapeLike(f)+"%")
		}
	}
	return tokens
}

func scanBookingContactSuggestion(row pgx.Row) (BookingContactSuggestion, error) {
	var item BookingContactSuggestion
	var rawAnswers []byte
	err := row.Scan(
		&item.BookingID,
		&item.ContactName,
		&item.ContactPhone,
		&item.AttendeeName,
		&item.Document,
		&item.Email,
		&rawAnswers,
		&item.LastBookingStart,
		&item.LastClinicName,
	)
	if err != nil {
		return item, err
	}
	item.Answers = map[string]string{}
	if len(rawAnswers) > 0 {
		if err = json.Unmarshal(rawAnswers, &item.Answers); err != nil {
			return item, err
		}
		if item.Answers == nil {
			item.Answers = map[string]string{}
		}
	}
	item.DifferentPerson = !strings.EqualFold(strings.TrimSpace(item.AttendeeName), strings.TrimSpace(item.ContactName))
	item.LastBookingStart = item.LastBookingStart.UTC()
	item.Source = "BOOKING"
	return item, nil
}

func queryBookingContactByID(ctx context.Context, q scheduleReader, workspace int64, clinicID *int64, bookingID int64) (BookingContactSuggestion, error) {
	sql := `SELECT
		b.id::text,
		b.contact_name,
		b.contact_phone,
		COALESCE(b.attendee_name, b.contact_name),
		COALESCE(CASE WHEN d.document_type = 'DNI' THEN d.document ELSE '' END, ''),
		COALESCE(d.email, ''),
		COALESCE(d.answers, '{}'::jsonb),
		b.start_at,
		COALESCE(b.clinic_snapshot->>'name', '')
	FROM bookings b
	LEFT JOIN booking_public_details d ON d.booking_id = b.id
	WHERE b.workspace_id = $1 AND b.id = $2`
	args := []any{workspace, bookingID}
	if clinicID != nil {
		sql += " AND b.clinic_id = $3"
		args = append(args, *clinicID)
	}
	item, err := scanBookingContactSuggestion(q.QueryRow(ctx, sql, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return BookingContactSuggestion{}, bookingMissing()
	}
	return item, err
}

func queryBookingContacts(ctx context.Context, q scheduleReader, workspace int64, clinicID *int64, params bookingContactQuery) ([]BookingContactSuggestion, error) {
	if params.bookingID != 0 {
		item, err := queryBookingContactByID(ctx, q, workspace, clinicID, params.bookingID)
		if err != nil {
			return nil, err
		}
		return []BookingContactSuggestion{item}, nil
	}

	digits := extractDigits(params.query)
	tokens := searchTokens(params.query)

	args := []any{workspace}
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}

	where := []string{"b.workspace_id = $1"}
	if clinicID != nil {
		where = append(where, "b.clinic_id = "+arg(*clinicID))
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
		return []BookingContactSuggestion{}, nil
	}
	where = append(where, "("+strings.Join(matchers, " OR ")+")")

	digitsExactRef := arg(digits)
	digitsPrefixRef := arg(escapeLike(digits) + "%")
	limitRef := arg(params.limit)

	dedupExpr := `CASE
		WHEN COALESCE(d.document, '') <> '' AND d.document_type = 'DNI' THEN
			'dni:' || d.document || '|' || lower(btrim(COALESCE(b.attendee_name, b.contact_name)))
		WHEN btrim(b.contact_phone) <> '' THEN
			'phone:' || lower(btrim(b.contact_phone)) || '|' || lower(btrim(COALESCE(b.attendee_name, b.contact_name)))
		ELSE
			'name:' || lower(btrim(b.contact_name)) || '|' || lower(btrim(COALESCE(b.attendee_name, b.contact_name)))
	END`

	query := `WITH latest AS (
		SELECT DISTINCT ON (` + dedupExpr + `)
			b.id,
			b.contact_name,
			b.contact_phone,
			COALESCE(b.attendee_name, b.contact_name) AS attendee_name,
			COALESCE(CASE WHEN d.document_type = 'DNI' THEN d.document ELSE '' END, '') AS document,
			COALESCE(d.email, '') AS email,
			COALESCE(d.answers, '{}'::jsonb) AS answers,
			b.start_at,
			b.created_at,
			COALESCE(b.clinic_snapshot->>'name', '') AS clinic_name
		FROM bookings b
		LEFT JOIN booking_public_details d ON d.booking_id = b.id
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY (` + dedupExpr + `), b.created_at DESC, b.id DESC
	)
	SELECT
		id::text,
		contact_name,
		contact_phone,
		attendee_name,
		document,
		email,
		answers,
		start_at,
		clinic_name
	FROM latest
	ORDER BY
		CASE
			WHEN ` + digitsExactRef + ` <> '' AND document = ` + digitsExactRef + ` THEN 0
			WHEN ` + digitsExactRef + ` <> '' AND document LIKE ` + digitsPrefixRef + ` ESCAPE '\' THEN 1
			ELSE 2
		END,
		created_at DESC,
		id DESC
	LIMIT ` + limitRef

	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := []BookingContactSuggestion{}
	for rows.Next() {
		item, err := scanBookingContactSuggestion(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

func classifyBookingQuestion(key, label string) string {
	combined := foldSearchText(strings.TrimSpace(key + " " + label))
	switch {
	case strings.Contains(combined, "afiliad") || strings.Contains(combined, "credencial") || strings.Contains(combined, "nro de socio") || strings.Contains(combined, "numero de socio"):
		return "affiliate"
	case strings.Contains(combined, "obra social") || strings.Contains(combined, "cobertura") || strings.Contains(combined, "prepaga") || strings.Contains(combined, "mutual") || strings.Contains(combined, "financiador"):
		return "insurance"
	case combined == "plan" || strings.HasPrefix(combined, "plan ") || strings.HasSuffix(combined, " plan") || strings.Contains(combined, "plan de salud"):
		return "plan"
	case strings.Contains(combined, "domicilio") || strings.Contains(combined, "direccion"):
		return "address"
	default:
		return ""
	}
}

func mergePatientDirectoryContacts(
	ctx context.Context,
	tx pgx.Tx,
	ownerUser string,
	workspace int64,
	contextIDs []int64,
	params bookingContactQuery,
	items []BookingContactSuggestion,
) ([]BookingContactSuggestion, error) {
	if params.bookingID != 0 || len(contextIDs) == 0 {
		return items, nil
	}

	digits := extractDigits(params.query)
	tokens := searchTokens(params.query)
	form, _, err := readBookingForm(ctx, tx, workspace)
	if err != nil {
		return nil, err
	}

	buildAnswers := func(provider, plan, affiliate, address string) map[string]string {
		ans := map[string]string{}
		for _, q := range form.Questions {
			switch classifyBookingQuestion(q.Key, q.Label) {
			case "insurance":
				if provider != "" {
					ans[q.Key] = provider
				}
			case "plan":
				if plan != "" {
					ans[q.Key] = plan
				}
			case "affiliate":
				if affiliate != "" {
					ans[q.Key] = affiliate
				}
			case "address":
				if address != "" {
					ans[q.Key] = address
				}
			}
		}
		return ans
	}

	indexByIdentity := map[string]int{}
	for idx, it := range items {
		nameKey := foldSearchText(strings.TrimSpace(it.AttendeeName))
		if it.Document != "" {
			indexByIdentity["dni:"+it.Document+"|"+nameKey] = idx
			indexByIdentity["dni:"+it.Document] = idx
		} else if nameKey != "" {
			indexByIdentity["name:"+nameKey] = idx
		}
	}

	for _, ctxID := range contextIDs {
		if err := db.BindClinicalScope(ctx, tx, ownerUser, ctxID); err != nil {
			return nil, err
		}

		args := []any{ownerUser, ctxID}
		arg := func(v any) string {
			args = append(args, v)
			return "$" + strconv.Itoa(len(args))
		}

		matchers := []string{}
		if len(tokens) > 0 {
			textExpr := "lower(translate(p.full_name || ' ' || COALESCE(p.email, ''), " + arg(sqlFoldFrom) + ", " + arg(sqlFoldTo) + "))"
			tokenChecks := make([]string, 0, len(tokens))
			for _, tok := range tokens {
				tokenChecks = append(tokenChecks, textExpr+" LIKE "+arg(tok)+" ESCAPE '\\'")
			}
			matchers = append(matchers, "("+strings.Join(tokenChecks, " AND ")+")")
		}
		if len(digits) >= 2 {
			matchers = append(matchers, "(COALESCE(p.national_id, '') LIKE "+arg(escapeLike(digits)+"%")+" ESCAPE '\\')")
			if len(digits) >= 4 {
				matchers = append(matchers, "(COALESCE(p.national_id, '') LIKE "+arg("%"+escapeLike(digits)+"%")+" ESCAPE '\\')")
			}
		}
		if len(digits) >= 3 {
			matchers = append(matchers, "(regexp_replace(COALESCE(p.phone, ''), '[^0-9]', '', 'g') LIKE "+arg("%"+escapeLike(digits)+"%")+" ESCAPE '\\')")
		}
		if len(matchers) == 0 {
			continue
		}

		digitsRef := arg(digits)
		digitsPrefixRef := arg(escapeLike(digits) + "%")
		limitRef := arg(params.limit)

		sql := `SELECT
			p.id::text,
			p.full_name,
			COALESCE(p.national_id, ''),
			COALESCE(p.phone, ''),
			COALESCE(p.email, ''),
			COALESCE(p.address, ''),
			COALESCE(p.insurance_info, '{}'::jsonb),
			p.updated_at
		FROM patients p
		WHERE p.user_id = $1
		  AND p.specialty_context_id = $2
		  AND p.annulled_at IS NULL
		  AND (` + strings.Join(matchers, " OR ") + `)
		ORDER BY
			CASE
				WHEN ` + digitsRef + ` <> '' AND p.national_id = ` + digitsRef + ` THEN 0
				WHEN ` + digitsRef + ` <> '' AND COALESCE(p.national_id, '') LIKE ` + digitsPrefixRef + ` ESCAPE '\' THEN 1
				ELSE 2
			END,
			p.updated_at DESC,
			p.id DESC
		LIMIT ` + limitRef

		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var pid, fullName, nationalID, phone, email, address string
			var rawInsurance []byte
			var updatedAt time.Time
			if err := rows.Scan(&pid, &fullName, &nationalID, &phone, &email, &address, &rawInsurance, &updatedAt); err != nil {
				rows.Close()
				return nil, err
			}
			fullName = strings.TrimSpace(fullName)
			nationalID = strings.TrimSpace(nationalID)
			if !dniPattern.MatchString(nationalID) {
				nationalID = ""
			}
			phone = strings.TrimSpace(phone)
			email = strings.TrimSpace(email)
			address = strings.TrimSpace(address)
			var ins struct {
				ProviderName    string `json:"providerName"`
				PlanName        string `json:"planName"`
				AffiliateNumber string `json:"affiliateNumber"`
			}
			if len(rawInsurance) > 0 {
				_ = json.Unmarshal(rawInsurance, &ins)
			}
			derivedAnswers := buildAnswers(
				strings.TrimSpace(ins.ProviderName),
				strings.TrimSpace(ins.PlanName),
				strings.TrimSpace(ins.AffiliateNumber),
				address,
			)

			nameKey := foldSearchText(fullName)
			existingIdx := -1
			if nationalID != "" {
				if idx, ok := indexByIdentity["dni:"+nationalID+"|"+nameKey]; ok {
					existingIdx = idx
				} else if idx, ok := indexByIdentity["dni:"+nationalID]; ok && !items[idx].DifferentPerson {
					existingIdx = idx
				}
			} else if nameKey != "" {
				if idx, ok := indexByIdentity["name:"+nameKey]; ok {
					existingIdx = idx
				}
			}

			if existingIdx >= 0 {
				if items[existingIdx].ContactPhone == "" && phone != "" {
					items[existingIdx].ContactPhone = phone
				}
				if items[existingIdx].Email == "" && email != "" {
					items[existingIdx].Email = email
				}
				for k, v := range derivedAnswers {
					if items[existingIdx].Answers[k] == "" {
						items[existingIdx].Answers[k] = v
					}
				}
				continue
			}

			if len(items) >= params.limit {
				continue
			}
			suggestion := BookingContactSuggestion{
				BookingID:        "patient:" + pid,
				Source:           "PATIENT",
				ContactName:      fullName,
				ContactPhone:     phone,
				AttendeeName:     fullName,
				DifferentPerson:  false,
				Document:         nationalID,
				Email:            email,
				Answers:          derivedAnswers,
				LastBookingStart: time.Time{},
				LastClinicName:   "",
			}
			newIdx := len(items)
			items = append(items, suggestion)
			if nationalID != "" {
				indexByIdentity["dni:"+nationalID+"|"+nameKey] = newIdx
				indexByIdentity["dni:"+nationalID] = newIdx
			} else if nameKey != "" {
				indexByIdentity["name:"+nameKey] = newIdx
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	return items, nil
}

func doctorCompletedContextIDs(ctx context.Context, q scheduleReader, workspace int64) ([]int64, error) {
	rows, err := q.Query(ctx, "SELECT id FROM doctor_specialty_contexts WHERE workspace_id=$1 AND onboarding_completed ORDER BY id LIMIT 10", workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func staffViewablePatientContextIDs(ctx context.Context, q scheduleReader, accessID string, workspace int64) ([]int64, error) {
	var canView bool
	if err := q.QueryRow(ctx, "SELECT 'patients_view' = ANY(permissions) FROM staff_access WHERE id=$1 AND workspace_id=$2 AND active", accessID, workspace).Scan(&canView); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if !canView {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT x.specialty_context_id
		FROM staff_access_specialties x
		JOIN doctor_specialty_contexts sc ON sc.id = x.specialty_context_id AND sc.workspace_id = x.workspace_id
		WHERE x.access_id = $1 AND x.workspace_id = $2 AND sc.onboarding_completed
		ORDER BY x.specialty_context_id
		LIMIT 10
	`, accessID, workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Service) bookingContacts(w http.ResponseWriter, r *http.Request, user string) error {
	params, err := parseBookingContactQuery(r)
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
	items, err := queryBookingContacts(r.Context(), tx, workspace, nil, params)
	if err != nil {
		return err
	}
	if params.bookingID == 0 {
		contextIDs, err := doctorCompletedContextIDs(r.Context(), tx, workspace)
		if err != nil {
			return err
		}
		items, err = mergePatientDirectoryContacts(r.Context(), tx, user, workspace, contextIDs, params, items)
		if err != nil {
			return err
		}
	} else if len(items) == 1 && items[0].Document != "" {
		var bookingContextID int64
		if err := tx.QueryRow(r.Context(), "SELECT specialty_context_id FROM bookings WHERE workspace_id=$1 AND id=$2", workspace, params.bookingID).Scan(&bookingContextID); err == nil && bookingContextID > 0 {
			if bindErr := db.BindClinicalScope(r.Context(), tx, user, bookingContextID); bindErr == nil {
				var recID string
				if qErr := tx.QueryRow(r.Context(), "SELECT id::text FROM patients WHERE user_id=$1 AND specialty_context_id=$2 AND national_id=$3 AND annulled_at IS NULL LIMIT 1", user, bookingContextID, items[0].Document).Scan(&recID); qErr == nil {
					items[0].RegisteredRecordID = recID
				}
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	api.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (s *Service) staffBookingContacts(w http.ResponseWriter, r *http.Request) error {
	admission, err := s.staffAdmission(r, "create")
	if err != nil {
		return err
	}
	admission.clinic = r.PathValue("clinicId")
	params, err := parseBookingContactQuery(r)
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
	clinicID, err := decimal(admission.clinic, true)
	if err != nil {
		return err
	}
	var workspace int64
	if err = tx.QueryRow(r.Context(), "SELECT id FROM doctor_workspaces WHERE user_id=$1", admission.owner).Scan(&workspace); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return api.Failure(409, "ONBOARDING_REQUIRED", "Completá la configuración del médico.")
		}
		return err
	}
	items, err := queryBookingContacts(r.Context(), tx, workspace, &clinicID, params)
	if err != nil {
		return err
	}
	if params.bookingID == 0 {
		contextIDs, err := staffViewablePatientContextIDs(r.Context(), tx, admission.access, workspace)
		if err != nil {
			return err
		}
		items, err = mergePatientDirectoryContacts(r.Context(), tx, admission.owner, workspace, contextIDs, params, items)
		if err != nil {
			return err
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	api.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

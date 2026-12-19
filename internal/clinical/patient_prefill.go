package clinical

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/syntah/doctorchart-backend-go/db"
)

// PatientPrefillCandidate carries non-clinical contact and administrative intake
// data associated with a DNI from previous bookings (or another specialty chart
// of the same doctor) so first-time patient registration avoids re-typing.
type PatientPrefillCandidate struct {
	Source           string            `json:"source"`
	AttendeeName     string            `json:"attendeeName"`
	ContactName      string            `json:"contactName"`
	DifferentPerson  bool              `json:"differentPerson"`
	Document         string            `json:"document"`
	Phone            string            `json:"phone,omitempty"`
	Email            string            `json:"email,omitempty"`
	Insurance        string            `json:"insurance,omitempty"`
	Plan             string            `json:"plan,omitempty"`
	AffiliateNumber  string            `json:"affiliateNumber,omitempty"`
	Address          string            `json:"address,omitempty"`
	Answers          map[string]string `json:"answers,omitempty"`
	QuestionLabels   map[string]string `json:"questionLabels,omitempty"`
	LastBookingStart *time.Time        `json:"lastBookingStart,omitempty"`
}

func foldPrefillToken(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range strings.TrimSpace(raw) {
		switch unicode.ToLower(r) {
		case 'á', 'à', 'â', 'ã', 'ä':
			b.WriteRune('a')
		case 'é', 'è', 'ê', 'ë':
			b.WriteRune('e')
		case 'í', 'ì', 'î', 'ï':
			b.WriteRune('i')
		case 'ó', 'ò', 'ô', 'õ', 'ö':
			b.WriteRune('o')
		case 'ú', 'ù', 'û', 'ü':
			b.WriteRune('u')
		case 'ñ':
			b.WriteRune('n')
		case 'ç':
			b.WriteRune('c')
		default:
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

func classifyIntakeQuestion(key, label string) string {
	combined := foldPrefillToken(key + " " + label)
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

func lookupPatientPrefillByDNI(
	ctx context.Context,
	tx pgx.Tx,
	ownerID string,
	currentContextID int64,
	dni string,
	includeOtherContexts bool,
) ([]PatientPrefillCandidate, error) {
	cleanDNI := strings.TrimSpace(dni)
	if cleanDNI == "" {
		return nil, nil
	}

	rows, err := tx.Query(ctx, `
		WITH matched AS (
			SELECT DISTINCT ON (lower(btrim(COALESCE(b.attendee_name, b.contact_name))))
				b.contact_name,
				b.contact_phone,
				COALESCE(b.attendee_name, b.contact_name) AS attendee_name,
				d.document,
				d.email,
				COALESCE(d.answers, '{}'::jsonb) AS answers,
				COALESCE(d.form_snapshot, '{}'::jsonb) AS form_snapshot,
				b.start_at,
				b.created_at,
				b.id
			FROM bookings b
			JOIN doctor_workspaces w ON w.id = b.workspace_id
			JOIN booking_public_details d ON d.booking_id = b.id
			WHERE w.user_id = $1
			  AND d.document_type = 'DNI'
			  AND d.document = $2
			ORDER BY lower(btrim(COALESCE(b.attendee_name, b.contact_name))), b.created_at DESC, b.id DESC
		)
		SELECT contact_name, contact_phone, attendee_name, document, email, answers, form_snapshot, start_at
		FROM matched
		ORDER BY created_at DESC, id DESC
		LIMIT 5
	`, ownerID, cleanDNI)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	candidates := []PatientPrefillCandidate{}
	seenNames := map[string]bool{}

	for rows.Next() {
		var contactName, contactPhone, attendeeName, document, email string
		var rawAnswers, rawForm []byte
		var startAt time.Time
		if err := rows.Scan(&contactName, &contactPhone, &attendeeName, &document, &email, &rawAnswers, &rawForm, &startAt); err != nil {
			return nil, err
		}

		answers := map[string]string{}
		if len(rawAnswers) > 0 {
			_ = json.Unmarshal(rawAnswers, &answers)
		}
		var snapshot struct {
			Questions []struct {
				Key   string `json:"key"`
				Label string `json:"label"`
			} `json:"questions"`
		}
		if len(rawForm) > 0 {
			_ = json.Unmarshal(rawForm, &snapshot)
		}

		labelByKey := make(map[string]string, len(snapshot.Questions))
		for _, q := range snapshot.Questions {
			if strings.TrimSpace(q.Key) != "" && strings.TrimSpace(q.Label) != "" {
				labelByKey[q.Key] = strings.TrimSpace(q.Label)
			}
		}

		cleanAnswers := map[string]string{}
		questionLabels := map[string]string{}
		var insurance, plan, affiliate, address string
		for k, v := range answers {
			val := strings.TrimSpace(v)
			if val == "" {
				continue
			}
			cleanAnswers[k] = val
			lbl := labelByKey[k]
			if lbl != "" {
				questionLabels[k] = lbl
			}
			switch classifyIntakeQuestion(k, lbl) {
			case "insurance":
				if insurance == "" {
					insurance = val
				}
			case "plan":
				if plan == "" {
					plan = val
				}
			case "affiliate":
				if affiliate == "" {
					affiliate = val
				}
			case "address":
				if address == "" {
					address = val
				}
			}
		}

		utcStart := startAt.UTC()
		candidate := PatientPrefillCandidate{
			Source:           "BOOKING",
			AttendeeName:     strings.TrimSpace(attendeeName),
			ContactName:      strings.TrimSpace(contactName),
			DifferentPerson:  !strings.EqualFold(strings.TrimSpace(attendeeName), strings.TrimSpace(contactName)),
			Document:         strings.TrimSpace(document),
			Phone:            strings.TrimSpace(contactPhone),
			Email:            strings.TrimSpace(email),
			Insurance:        insurance,
			Plan:             plan,
			AffiliateNumber:  affiliate,
			Address:          address,
			LastBookingStart: &utcStart,
		}
		if len(cleanAnswers) > 0 {
			candidate.Answers = cleanAnswers
		}
		if len(questionLabels) > 0 {
			candidate.QuestionLabels = questionLabels
		}
		seenNames[foldPrefillToken(candidate.AttendeeName)] = true
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if includeOtherContexts && len(candidates) < 5 {
		ctxRows, err := tx.Query(ctx, `
			SELECT c.id
			FROM doctor_specialty_contexts c
			JOIN doctor_workspaces w ON w.id = c.workspace_id
			WHERE w.user_id = $1 AND c.id <> $2 AND c.onboarding_completed
			ORDER BY c.id
			LIMIT 10
		`, ownerID, currentContextID)
		if err != nil {
			return nil, err
		}
		otherContexts := []int64{}
		for ctxRows.Next() {
			var id int64
			if err := ctxRows.Scan(&id); err != nil {
				ctxRows.Close()
				return nil, err
			}
			otherContexts = append(otherContexts, id)
		}
		ctxRows.Close()
		if err := ctxRows.Err(); err != nil {
			return nil, err
		}

		if len(otherContexts) > 0 {
			defer func() {
				_ = db.BindClinicalScope(ctx, tx, ownerID, currentContextID)
			}()
			for _, otherCtxID := range otherContexts {
				if len(candidates) >= 5 {
					break
				}
				if err := db.BindClinicalScope(ctx, tx, ownerID, otherCtxID); err != nil {
					return nil, err
				}
				var fullName, phone, email, address string
				var rawInsurance []byte
				err := tx.QueryRow(ctx, `
					SELECT
						full_name,
						COALESCE(phone, ''),
						COALESCE(email, ''),
						COALESCE(address, ''),
						COALESCE(insurance_info, '{}'::jsonb)
					FROM patients
					WHERE user_id = $1 AND specialty_context_id = $2 AND national_id = $3 AND annulled_at IS NULL
					ORDER BY updated_at DESC, id DESC
					LIMIT 1
				`, ownerID, otherCtxID, cleanDNI).Scan(&fullName, &phone, &email, &address, &rawInsurance)
				if err != nil {
					continue
				}
				nameKey := foldPrefillToken(fullName)
				if seenNames[nameKey] {
					continue
				}
				var ins struct {
					ProviderName    string `json:"providerName"`
					PlanName        string `json:"planName"`
					AffiliateNumber string `json:"affiliateNumber"`
				}
				if len(rawInsurance) > 0 {
					_ = json.Unmarshal(rawInsurance, &ins)
				}
				seenNames[nameKey] = true
				candidates = append(candidates, PatientPrefillCandidate{
					Source:          "PATIENT",
					AttendeeName:    strings.TrimSpace(fullName),
					ContactName:     strings.TrimSpace(fullName),
					DifferentPerson: false,
					Document:        cleanDNI,
					Phone:           strings.TrimSpace(phone),
					Email:           strings.TrimSpace(email),
					Address:         strings.TrimSpace(address),
					Insurance:       strings.TrimSpace(ins.ProviderName),
					Plan:            strings.TrimSpace(ins.PlanName),
					AffiliateNumber: strings.TrimSpace(ins.AffiliateNumber),
				})
			}
		}
	}

	return candidates, nil
}

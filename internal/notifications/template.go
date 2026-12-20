package notifications

import (
	"bytes"
	"errors"
	"html/template"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/syntah/doctorchart-backend-go/internal/mailclient"
)

var bookingChangeHTML = template.Must(template.New("booking-change").Parse(`<!doctype html>
<html lang="es"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"></head>
<body style="margin:0;background:#f3f6f8;font-family:Arial,sans-serif;color:#19313f;">
<table role="presentation" width="100%" cellspacing="0" cellpadding="0" style="background:#f3f6f8;"><tr><td align="center" style="padding:24px 12px;">
<table role="presentation" width="100%" cellspacing="0" cellpadding="0" style="max-width:560px;background:#ffffff;border:1px solid #dce5ea;border-radius:16px;text-align:left;">
<tr><td style="padding:28px 28px 0;color:#08666a;font-size:16px;font-weight:bold;">DoctorChart</td></tr>
<tr><td style="padding:18px 28px 28px;">
<h1 style="margin:0 0 16px;font-size:25px;line-height:1.25;color:#19313f;">{{.Title}}</h1>
<table role="presentation" width="100%" cellspacing="0" cellpadding="0" style="background:#e5f4f1;border-radius:10px;"><tr><td style="padding:15px 16px;">
<div style="color:#08666a;font-size:13px;font-weight:bold;">{{.DateLabel}}</div>
<div style="margin-top:5px;color:#19313f;font-size:17px;font-weight:bold;line-height:1.4;">{{.When}}</div>
</td></tr></table>
{{if .ReasonLines}}<h2 style="margin:22px 0 8px;font-size:16px;">{{.ReasonLabel}}</h2>
<div style="font-size:15px;line-height:1.55;overflow-wrap:anywhere;">{{range .ReasonLines}}{{.}}<br>{{end}}</div>{{end}}
{{if .MeetingURL}}<table role="presentation" width="100%" cellspacing="0" cellpadding="0" style="margin-top:18px;background:#eef5ff;border:1px solid #c9ddf9;border-radius:10px;"><tr><td style="padding:15px 16px;">
<div style="color:#1b4d89;font-size:13px;font-weight:bold;">Teleconsulta por Google Meet</div>
<p style="margin:8px 0 12px;color:#19313f;font-size:14px;line-height:1.45;">Ingresá al enlace en el horario de tu turno:</p>
<a href="{{.MeetingURL}}" style="display:inline-block;padding:10px 16px;background:#1a73e8;border-radius:8px;color:#ffffff;text-decoration:none;font-size:14px;font-weight:bold;">Ingresar a Google Meet</a>
</td></tr></table>{{end}}
<p style="margin:22px 0 15px;color:#4f6471;font-size:15px;line-height:1.55;">{{.Instructions}}</p>
<table role="presentation" cellspacing="0" cellpadding="0"><tr><td bgcolor="#08666a" style="border-radius:9px;">
<a href="{{.URL}}" style="display:inline-block;padding:13px 20px;border:1px solid #08666a;border-radius:9px;color:#ffffff;text-decoration:none;font-size:15px;font-weight:bold;">{{.Action}}</a>
</td></tr></table>
{{if .AlternateURL}}<p style="margin:16px 0 0;"><a href="{{.AlternateURL}}" style="color:#08666a;font-size:15px;font-weight:bold;">Reprogramar para otra fecha</a></p>{{end}}
</td></tr>
<tr><td style="padding:16px 28px;border-top:1px solid #dce5ea;color:#4f6471;font-size:12px;line-height:1.45;">DoctorChart · Aviso administrativo de tu turno.</td></tr>
</table>
</td></tr></table>
</body></html>`))

type bookingChangeEmail struct {
	Title, DateLabel, When, ReasonLabel, Instructions, URL, Action string
	ReasonLines                                                    []string
	AlternateURL                                                   string
	MeetingURL                                                     string
}

var sameDayReminderHTML = template.Must(template.New("same-day-reminder").Parse(`<!doctype html>
<html lang="es"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"></head>
<body style="margin:0;background:#f3f6f8;font-family:Arial,Helvetica,sans-serif;color:#19313f;">
<table role="presentation" width="100%" cellspacing="0" cellpadding="0" style="background:#f3f6f8;"><tr><td align="center" style="padding:24px 12px;">
<table role="presentation" width="100%" cellspacing="0" cellpadding="0" style="max-width:560px;background:#ffffff;border:1px solid #dce5ea;border-radius:16px;text-align:left;overflow:hidden;">
<tr><td style="padding:22px 28px;background:#103e42;color:#ffffff;">
<table role="presentation" width="100%" cellspacing="0" cellpadding="0"><tr>
<td style="font-size:16px;font-weight:bold;letter-spacing:-0.01em;color:#ffffff;">DoctorChart</td>
<td align="right" style="font-size:12px;font-weight:bold;color:#c8efd9;">Recordatorio de hoy</td>
</tr></table>
</td></tr>
<tr><td style="padding:26px 28px 28px;">
<h1 style="margin:0 0 8px;font-size:24px;line-height:1.25;color:#103e42;">Hoy tenés turno</h1>
<p style="margin:0 0 18px;color:#4f6471;font-size:15px;line-height:1.5;">Te recordamos los datos de tu turno programado para hoy.</p>
<table role="presentation" width="100%" cellspacing="0" cellpadding="0" style="background:#e5f4f1;border:1px solid #bfe3dc;border-radius:12px;"><tr><td style="padding:16px 18px;">
<div style="color:#08666a;font-size:12px;font-weight:bold;text-transform:uppercase;letter-spacing:0.04em;">Horario del turno</div>
<div style="margin-top:6px;color:#103e42;font-size:20px;font-weight:bold;line-height:1.35;">{{.When}}</div>
</td></tr></table>
<table role="presentation" width="100%" cellspacing="0" cellpadding="0" style="margin-top:18px;border:1px solid #e2eaee;border-radius:12px;border-collapse:separate;">
{{if .DoctorName}}<tr><td style="padding:11px 16px;border-bottom:1px solid #edf2f5;color:#4f6471;font-size:13px;width:36%;">Profesional</td><td style="padding:11px 16px;border-bottom:1px solid #edf2f5;color:#19313f;font-size:14px;font-weight:bold;">{{.DoctorName}}</td></tr>{{end}}
{{if .Specialty}}<tr><td style="padding:11px 16px;border-bottom:1px solid #edf2f5;color:#4f6471;font-size:13px;width:36%;">Especialidad</td><td style="padding:11px 16px;border-bottom:1px solid #edf2f5;color:#19313f;font-size:14px;font-weight:bold;">{{.Specialty}}</td></tr>{{end}}
<tr><td style="padding:11px 16px;border-bottom:1px solid #edf2f5;color:#4f6471;font-size:13px;width:36%;">Modalidad</td><td style="padding:11px 16px;border-bottom:1px solid #edf2f5;color:#19313f;font-size:14px;font-weight:bold;">{{.ModalityLabel}}</td></tr>
{{if .ClinicName}}<tr><td style="padding:11px 16px;{{if .Address}}border-bottom:1px solid #edf2f5;{{end}}color:#4f6471;font-size:13px;width:36%;">Consultorio</td><td style="padding:11px 16px;{{if .Address}}border-bottom:1px solid #edf2f5;{{end}}color:#19313f;font-size:14px;font-weight:bold;">{{.ClinicName}}</td></tr>{{end}}
{{if .Address}}<tr><td style="padding:11px 16px;color:#4f6471;font-size:13px;width:36%;">Dirección</td><td style="padding:11px 16px;color:#19313f;font-size:14px;">{{.Address}}</td></tr>{{end}}
</table>
{{if .MeetingURL}}<table role="presentation" width="100%" cellspacing="0" cellpadding="0" style="margin-top:18px;background:#eef5ff;border:1px solid #c9ddf9;border-radius:12px;"><tr><td style="padding:16px 18px;">
<div style="color:#1b4d89;font-size:13px;font-weight:bold;">Teleconsulta por Google Meet</div>
<p style="margin:8px 0 12px;color:#19313f;font-size:14px;line-height:1.45;">Ingresá al enlace en el horario acordado:</p>
<a href="{{.MeetingURL}}" style="display:inline-block;padding:11px 18px;background:#1a73e8;border-radius:8px;color:#ffffff;text-decoration:none;font-size:14px;font-weight:bold;">Ingresar a Google Meet</a>
</td></tr></table>{{else if .Teleconsultation}}<table role="presentation" width="100%" cellspacing="0" cellpadding="0" style="margin-top:18px;background:#eef5ff;border:1px solid #c9ddf9;border-radius:12px;"><tr><td style="padding:14px 16px;">
<div style="color:#1b4d89;font-size:13px;font-weight:bold;">Teleconsulta por Google Meet</div>
<p style="margin:6px 0 0;color:#19313f;font-size:14px;line-height:1.45;">Podés consultar el enlace de ingreso desde Mis turnos en el horario de tu consulta.</p>
</td></tr></table>{{end}}
<p style="margin:22px 0 16px;color:#4f6471;font-size:14px;line-height:1.55;">¿Necesitás consultar, reprogramar o cancelar el turno? Entrá a Mis turnos con tu DNI y el correo de la reserva. Si ya verificaste este navegador, podés ingresar directamente durante 48 horas.</p>
{{if .PortalURL}}<table role="presentation" cellspacing="0" cellpadding="0"><tr><td bgcolor="#08666a" style="border-radius:9px;">
<a href="{{.PortalURL}}" style="display:inline-block;padding:13px 22px;border:1px solid #08666a;border-radius:9px;color:#ffffff;text-decoration:none;font-size:15px;font-weight:bold;">Ir a Mis turnos</a>
</td></tr></table>{{end}}
</td></tr>
<tr><td style="padding:16px 28px;border-top:1px solid #dce5ea;background:#fafcfd;color:#4f6471;font-size:12px;line-height:1.45;">DoctorChart · Aviso administrativo de tu turno. Este correo no contiene información clínica.</td></tr>
</table>
</td></tr></table>
</body></html>`))

type sameDayReminderEmail struct {
	When, DoctorName, Specialty, ClinicName, Address, ModalityLabel, MeetingURL, PortalURL string
	Teleconsultation                                                                       bool
}

var staffRecoveryHTML = template.Must(template.New("staff-recovery").Parse(`<!doctype html>
<html lang="es"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<body style="margin:0;background:#f3f6f8;color:#19313f;font-family:Arial,sans-serif">
<table role="presentation" width="100%" cellspacing="0" cellpadding="0"><tr><td align="center" style="padding:24px 12px">
<table role="presentation" width="100%" cellspacing="0" cellpadding="0" style="max-width:520px;background:#fff;border:1px solid #dce5ea;border-radius:16px;text-align:left">
<tr><td style="padding:28px">
<p style="margin:0;color:#08666a;font-weight:bold">DoctorChart · Secretaría</p>
<h1 style="font-size:24px;margin:20px 0 12px">Tu código de recuperación</h1>
<p style="line-height:1.5">Ingresalo en la pantalla de recuperación de Secretaría.</p>
<p style="background:#e5f4f1;border-radius:10px;padding:16px;text-align:center;color:#08666a;font-size:30px;letter-spacing:6px;font-weight:bold">{{.}}</p>
<p style="line-height:1.5">Vence en 15 minutos y se puede usar una sola vez. Si pediste otro, usá el último.</p>
<p style="line-height:1.5;color:#4f6471">Si no solicitaste el código, ignorá este correo. No lo compartas con nadie.</p>
</td></tr></table></td></tr></table></body></html>`))

func (s *Service) renderBookingChange(subject, key, recipient, when string, change bookingChange, cancelled bool, meetingURL string) (mailclient.Message, error) {
	view := bookingChangeEmail{
		Title: subject, DateLabel: "Nueva fecha y hora", When: when,
		ReasonLabel:  "Motivo de la reprogramación",
		Instructions: "Podés consultar el turno actualizado y gestionar la reserva en Mis turnos.",
		Action:       "Ver mis turnos", URL: s.origin + "/appointments/confirmation",
	}
	if !cancelled && strings.HasPrefix(meetingURL, "https://meet.google.com/") {
		view.MeetingURL = meetingURL
	}
	if cancelled {
		view.DateLabel = "Fecha y hora del turno cancelado"
		view.ReasonLabel = "Motivo de la cancelación"
		view.Instructions = "Para sacar un turno nuevo, entrá a DoctorChart, revisá los horarios disponibles y elegí el que te quede mejor."
		view.Action = "Buscar un nuevo turno"
		view.URL = s.origin + "/appointments"
		if change.PublicID != "" {
			view.URL += "/" + url.PathEscape(change.PublicID)
		}
	} else if change.ProposalVersion != "" && change.Reference != "" {
		link := func(action string) string {
			return s.origin + "/appointments/confirmation#" + url.Values{
				"action": {action}, "reference": {change.Reference}, "version": {change.ProposalVersion},
			}.Encode()
		}
		view.Action, view.URL = "Confirmar turno", link("confirm")
		view.Instructions = "Confirmá si podés asistir en el nuevo horario. Si no te sirve, elegí otro horario disponible."
		view.AlternateURL = link("reschedule")
	}
	text := subject + ".\n\n" + view.DateLabel + "\n" + view.When
	if change.Reason != "" {
		view.ReasonLines = strings.Split(change.Reason, "\n")
		text += "\n\n" + view.ReasonLabel + "\n" + change.Reason
	}
	if view.MeetingURL != "" {
		text += "\n\nTeleconsulta por Google Meet\nIngresá al enlace en el horario de tu turno: " + view.MeetingURL
	}
	text += "\n\n" + view.Instructions + "\n" + view.Action + ": " + view.URL
	if view.AlternateURL != "" {
		text += "\nReprogramar para otra fecha: " + view.AlternateURL
	}
	text += "\n\nDoctorChart · Aviso administrativo de tu turno.\n"
	var html bytes.Buffer
	if err := bookingChangeHTML.Execute(&html, view); err != nil {
		return mailclient.Message{}, err
	}
	return mailclient.Message{
		ID: "doctorchart:" + Hash(key), Category: "appointments", To: recipient,
		Subject: subject, Text: text, HTML: html.String(),
	}, nil
}

func (s *Service) renderSameDayReminder(key, recipient string, m Message, zone *time.Location) (mailclient.Message, error) {
	local := m.Start.In(zone)
	clock := local.Format("15:04")
	when := local.Format("02/01/2006 a las 15:04 (MST)")
	subject := "Hoy tenés turno a las " + clock
	tele := strings.EqualFold(strings.TrimSpace(m.Modality), "TELECONSULTATION")
	modalityLabel := "Presencial"
	if tele {
		modalityLabel = "Teleconsulta"
	}
	address := strings.TrimSpace(m.Address)
	if tele {
		address = ""
	}
	meetingURL := ""
	if strings.HasPrefix(m.MeetingURL, "https://meet.google.com/") {
		meetingURL = m.MeetingURL
	}
	portalURL := ""
	if s.origin != "" {
		portalURL = s.origin + "/appointments/confirmation"
	}
	view := sameDayReminderEmail{
		When:             when,
		DoctorName:       strings.TrimSpace(m.DoctorName),
		Specialty:        strings.TrimSpace(m.Specialty),
		ClinicName:       strings.TrimSpace(m.ClinicName),
		Address:          address,
		ModalityLabel:    modalityLabel,
		MeetingURL:       meetingURL,
		PortalURL:        portalURL,
		Teleconsultation: tele,
	}
	var text strings.Builder
	text.WriteString(subject + ".\n\n")
	text.WriteString("Fecha y hora: " + when + "\n")
	if view.DoctorName != "" {
		text.WriteString("Profesional: " + view.DoctorName + "\n")
	}
	if view.Specialty != "" {
		text.WriteString("Especialidad: " + view.Specialty + "\n")
	}
	text.WriteString("Modalidad: " + view.ModalityLabel + "\n")
	if view.ClinicName != "" {
		text.WriteString("Consultorio: " + view.ClinicName + "\n")
	}
	if view.Address != "" {
		text.WriteString("Dirección: " + view.Address + "\n")
	}
	if view.MeetingURL != "" {
		text.WriteString("\nTeleconsulta por Google Meet\nIngresá al enlace en el horario de tu turno: " + view.MeetingURL + "\n")
	}
	text.WriteString("\n¿Necesitás reprogramar, cancelar o consultar un turno? Entrá a DoctorChart → Mis turnos. Ingresá tu DNI y el correo de la reserva, y usá el código que te llega por email. Si ya verificaste este navegador, podés entrar directamente durante 48 horas.")
	if view.PortalURL != "" {
		text.WriteString("\nIr a Mis turnos: " + view.PortalURL)
	}
	text.WriteString("\n\nDoctorChart · Aviso administrativo de tu turno. Este correo no contiene información clínica.\n")

	var html bytes.Buffer
	if err := sameDayReminderHTML.Execute(&html, view); err != nil {
		return mailclient.Message{}, err
	}
	return mailclient.Message{
		ID: "doctorchart:" + Hash(key), Category: "appointments", To: recipient,
		Subject: subject, Text: text.String(), HTML: html.String(),
	}, nil
}

func (s *Service) render(kind, key string, m Message) (mailclient.Message, error) {
	if m.Date.IsZero() {
		return mailclient.Message{}, errors.New("missing notification date")
	}
	recipient, err := mail.ParseAddress(m.To)
	if err != nil || recipient.Address != m.To {
		return mailclient.Message{}, errors.New("invalid recipient")
	}
	subject, text := "", ""
	if kind == "STAFF_INVITATION" {
		link, err := url.Parse(m.StaffOrigin)
		if err != nil || link.Scheme != "https" || link.Host == "" || link.User != nil ||
			link.Path != "" || link.RawQuery != "" || link.ForceQuery || link.Fragment != "" || len(m.Code) != 43 {
			return mailclient.Message{}, errors.New("invalid staff invitation")
		}
		link.Path = "/staff/activate"
		link.Fragment = "invite=" + m.Code
		subject = "Invitación a la agenda de DoctorChart"
		text = "Un profesional te invitó a gestionar su agenda en DoctorChart.\n\n" +
			"Aceptá la invitación desde este enlace privado:\n" + link.String() +
			"\n\nEl enlace es de un solo uso y vence el " + m.Expires.UTC().Format("02/01/2006 15:04") +
			" UTC. Si ya tenés cuenta de secretaría, usá tu contraseña actual."
	} else if kind == "BOOKING_PORTAL_CODE" {
		subject = "Tu código de DoctorChart"
		text = "Tu código para acceder a Mis turnos es:\n\n" + m.Code + "\n\nVence en 10 minutos. Si no lo pediste, ignorá este correo."
	} else if kind == "STAFF_RECOVERY" {
		subject = "Tu código para recuperar el acceso a DoctorChart"
		text = "Ingresá este código de seis dígitos en la pantalla de recuperación de Secretaría:\n\n" + m.Code + "\n\nVence en 15 minutos y se puede usar una sola vez. Si pediste otro, usá el último.\n\nSi no solicitaste el código, ignorá este correo. No lo compartas con nadie."
		var html bytes.Buffer
		if err := staffRecoveryHTML.Execute(&html, m.Code); err != nil {
			return mailclient.Message{}, err
		}
		return mailclient.Message{ID: "doctorchart:" + Hash(key), Category: "security",
			To: recipient.Address, Subject: subject, Text: text, HTML: html.String()}, nil
	} else {
		switch kind {
		case "BOOKING_CONFIRMED":
			subject = "Tu turno está confirmado"
		case "BOOKING_RESCHEDULED":
			subject = "Tu turno fue reprogramado"
			if m.Change != nil && m.Change.ProposalVersion != "" {
				subject = "Confirmá el nuevo horario de tu turno"
			}
		case "BOOKING_CANCELLED":
			subject = "Tu turno fue cancelado"
		case "BOOKING_REMINDER":
			subject = "Recordatorio de tu turno"
		default:
			return mailclient.Message{}, errors.New("unknown notification kind")
		}
		zone, err := time.LoadLocation(m.Timezone)
		if err != nil {
			return mailclient.Message{}, err
		}
		when := m.Start.In(zone).Format("02/01/2006 a las 15:04 (MST)")
		if kind == "BOOKING_REMINDER" && m.SameDay {
			return s.renderSameDayReminder(key, recipient.Address, m, zone)
		}
		if m.Change != nil && (kind == "BOOKING_CANCELLED" || kind == "BOOKING_RESCHEDULED") {
			return s.renderBookingChange(subject, key, recipient.Address, when, *m.Change, kind == "BOOKING_CANCELLED", m.MeetingURL)
		}
		text = subject + ".\nFecha y hora: " + when + "."
		if kind != "BOOKING_CANCELLED" && strings.HasPrefix(m.MeetingURL, "https://meet.google.com/") {
			text += "\n\nTeleconsulta por Google Meet:\n" + m.MeetingURL
		}
	}
	if strings.HasPrefix(kind, "BOOKING_") {
		text += "\n\n¿Necesitás reprogramar, cancelar o consultar un turno? Entrá a DoctorChart → Mis turnos. Ingresá tu DNI y el correo de la reserva, y usá el código que te llega por email. Si ya verificaste este navegador, podés entrar directamente durante 48 horas."
	}
	text += "\n\nDoctor Chart · Aviso administrativo. Este correo no contiene información clínica.\n"
	category := ""
	if strings.HasPrefix(kind, "BOOKING_") {
		category = "appointments"
	}
	return mailclient.Message{
		ID: "doctorchart:" + Hash(key), Category: category, To: recipient.Address, Subject: subject, Text: text,
	}, nil
}

-- Migración incremental v24 -> v25: Sobreturnos administrativos sin límite de días ni horarios.
-- Preserva íntegramente todos los turnos, pacientes, historias clínicas y configuraciones existentes.

ALTER TABLE public.bookings
    ADD COLUMN is_overbooking boolean DEFAULT false NOT NULL;

ALTER TABLE public.bookings
    DROP CONSTRAINT bookings_provenance_check;

ALTER TABLE public.bookings
    ADD CONSTRAINT bookings_provenance_check CHECK (
        (jsonb_typeof(provenance) = 'object'::text)
        AND (COALESCE((provenance ->> 'kind'::text), ''::text) = ANY (ARRAY[
            'LEGACY_CONTEXT_ONLY'::text,
            'SCHEDULE_BLOCK'::text,
            'OVERBOOKING'::text
        ]))
    );

ALTER TABLE public.bookings
    DROP CONSTRAINT bookings_owner_interval_exclusion;

ALTER TABLE public.bookings
    ADD CONSTRAINT bookings_owner_interval_exclusion EXCLUDE USING gist (
        numrange((workspace_id)::numeric, (workspace_id)::numeric, '[]'::text) WITH &&,
        tstzrange(start_at, end_at, '[)'::text) WITH &&
    ) WHERE (((status)::text <> 'CANCELLED'::text) AND (NOT is_overbooking));

CREATE OR REPLACE FUNCTION public.validate_booking_owner_transition() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog'
    AS $_$
DECLARE source public.schedule_blocks%ROWTYPE; zone text; local_start timestamp; minute integer; moving boolean;
BEGIN
 PERFORM id FROM public.doctor_specialty_contexts WHERE id=NEW.specialty_context_id FOR SHARE;
 IF NEW.patient_id IS NOT NULL AND NOT EXISTS(SELECT 1 FROM public.patients p WHERE p.id=NEW.patient_id AND p.workspace_id=NEW.workspace_id AND p.specialty_context_id=NEW.specialty_context_id) THEN
  RAISE EXCEPTION 'booking patient context mismatch' USING ERRCODE='23514',CONSTRAINT='bookings_patient_context_fkey';
 END IF;
 IF NEW.patient_id IS NOT NULL AND (TG_OP='INSERT' OR OLD.patient_id IS DISTINCT FROM NEW.patient_id) THEN
  PERFORM 1 FROM public.patients p WHERE p.id=NEW.patient_id AND p.annulled_at IS NULL FOR SHARE;
  IF NOT FOUND THEN
   RAISE EXCEPTION 'booking requires an active patient' USING ERRCODE='23514',CONSTRAINT='bookings_patient_active_check';
  END IF;
 END IF;
 moving:=TG_OP='INSERT';
 IF TG_OP='UPDATE' THEN
  IF NEW.id<>OLD.id OR NEW.workspace_id<>OLD.workspace_id OR NEW.created_at<>OLD.created_at OR NEW.version<>OLD.version+1 THEN
   RAISE EXCEPTION 'booking immutable identity or version mismatch' USING ERRCODE='23514',CONSTRAINT='bookings_identity_version_check';
  END IF;
  IF NEW.specialty_context_id<>OLD.specialty_context_id OR NEW.specialty_snapshot IS DISTINCT FROM OLD.specialty_snapshot THEN
   RAISE EXCEPTION 'booking specialty is immutable' USING ERRCODE='23514',CONSTRAINT='bookings_context_immutable';
  END IF;
  IF NEW.is_overbooking IS DISTINCT FROM OLD.is_overbooking THEN
   RAISE EXCEPTION 'booking overbooking flag is immutable' USING ERRCODE='23514',CONSTRAINT='bookings_overbooking_immutable';
  END IF;
  IF NEW.contact_name<>OLD.contact_name OR NEW.contact_phone<>OLD.contact_phone OR
     (NEW.patient_id IS DISTINCT FROM OLD.patient_id AND (OLD.patient_id IS NOT NULL OR NEW.patient_id IS NULL)) THEN
   RAISE EXCEPTION 'booking contact or existing patient link is immutable' USING ERRCODE='23514',CONSTRAINT='bookings_contact_check';
  END IF;
  moving:=(NEW.start_at,NEW.end_at,NEW.clinic_id) IS DISTINCT FROM (OLD.start_at,OLD.end_at,OLD.clinic_id) OR NEW.provenance IS DISTINCT FROM OLD.provenance OR NEW.clinic_snapshot IS DISTINCT FROM OLD.clinic_snapshot;
  IF moving AND (OLD.status<>'CONFIRMED' OR NEW.status<>'CONFIRMED' OR NEW.patient_id IS DISTINCT FROM OLD.patient_id) THEN
   RAISE EXCEPTION 'booking cannot be rescheduled in current state' USING ERRCODE='23514',CONSTRAINT='bookings_transition_check';
  END IF;
  IF NEW.status<>OLD.status AND NOT ((OLD.status='CONFIRMED' AND NEW.status IN ('CHECKED_IN','NO_SHOW','CANCELLED')) OR (OLD.status='CHECKED_IN' AND NEW.status IN ('COMPLETED','CANCELLED'))) THEN
   RAISE EXCEPTION 'invalid booking status transition' USING ERRCODE='23514',CONSTRAINT='bookings_transition_check';
  END IF;
 ELSE
  IF NEW.specialty_snapshot IS DISTINCT FROM (SELECT jsonb_build_object('id',s.id::text,'code',s.code,'name',s.display_name) FROM public.doctor_specialty_contexts c JOIN public.specialties s ON s.id=c.specialty_id WHERE c.id=NEW.specialty_context_id AND c.workspace_id=NEW.workspace_id) THEN
   RAISE EXCEPTION 'booking specialty snapshot mismatch' USING ERRCODE='23514';
  END IF;
 END IF;
 IF moving THEN
  IF NEW.is_overbooking THEN
   IF NEW.provenance->>'kind' IS DISTINCT FROM 'OVERBOOKING' THEN
    RAISE EXCEPTION 'overbooking requires OVERBOOKING provenance' USING ERRCODE='23514';
   END IF;
   IF NEW.clinic_snapshot IS DISTINCT FROM public.booking_clinic_snapshot(NEW.clinic_id) THEN
    RAISE EXCEPTION 'overbooking clinic snapshot mismatch' USING ERRCODE='23514';
   END IF;
  ELSE
   IF NEW.provenance->>'kind' IS DISTINCT FROM 'SCHEDULE_BLOCK' OR COALESCE(NEW.provenance->>'blockId','') !~ '^[1-9][0-9]*$' THEN
    RAISE EXCEPTION 'new/rescheduled booking requires exact block provenance' USING ERRCODE='23514';
   END IF;
   SELECT * INTO source FROM public.schedule_blocks b WHERE b.id=(NEW.provenance->>'blockId')::bigint AND b.clinic_id=NEW.clinic_id AND b.workspace_id=NEW.workspace_id AND b.specialty_context_id=NEW.specialty_context_id FOR SHARE;
   IF NOT FOUND OR NEW.provenance IS DISTINCT FROM public.booking_block_snapshot(source.id) OR NEW.clinic_snapshot IS DISTINCT FROM public.booking_clinic_snapshot(NEW.clinic_id) THEN
    RAISE EXCEPTION 'booking block provenance mismatch' USING ERRCODE='23514';
   END IF;
   zone:=NEW.provenance->>'timezone'; local_start:=NEW.start_at AT TIME ZONE zone;
   minute:=extract(hour FROM local_start)::int*60+extract(minute FROM local_start)::int;
   IF extract(second FROM local_start)<>0 OR minute<source.start_minute OR minute+source.slot_minutes>source.end_minute OR (minute-source.start_minute)%source.slot_minutes<>0 OR NEW.end_at-NEW.start_at<>make_interval(mins=>source.slot_minutes) THEN
    RAISE EXCEPTION 'booking interval contradicts block' USING ERRCODE='23514';
   END IF;
   IF (source.weekday IS NOT NULL AND (extract(isodow FROM local_start)::int<>source.weekday OR EXISTS(SELECT 1 FROM public.schedule_exceptions e WHERE e.clinic_id=NEW.clinic_id AND local_start::date BETWEEN e.from_date AND e.through_date))) OR
      (source.exception_id IS NOT NULL AND NOT EXISTS(SELECT 1 FROM public.schedule_exceptions e WHERE e.id=source.exception_id AND local_start::date BETWEEN e.from_date AND e.through_date)) THEN
    RAISE EXCEPTION 'booking date contradicts block exception' USING ERRCODE='23514';
   END IF;
  END IF;
 END IF;
 RETURN NEW;
END $_$;

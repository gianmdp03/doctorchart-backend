-- Migración incremental v25 -> v26: Ampliar primary_diagnosis_description a text.
-- El campo de formulario "Evaluación / diagnóstico" es un TEXTAREA sin límite de 255 caracteres;
-- conservar varchar(255) provoca errores SQLSTATE 22001 al guardar evaluaciones clínicas extensas.
-- Preserva íntegramente todas las historias clínicas, pacientes y configuraciones existentes.

ALTER TABLE public.clinical_encounters
    ALTER COLUMN primary_diagnosis_description TYPE text;

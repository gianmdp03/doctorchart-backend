package clinical

import "testing"

func TestClassifyIntakeQuestion(t *testing.T) {
	cases := []struct {
		key, label, want string
	}{
		{"q1", "Obra social o prepaga", "insurance"},
		{"cobertura", "Cobertura médica", "insurance"},
		{"q2", "Plan", "plan"},
		{"plan_salud", "Plan de salud", "plan"},
		{"q3", "Nº de afiliado", "affiliate"},
		{"nro_socio", "Número de socio / credencial", "affiliate"},
		{"q4", "Domicilio actual", "address"},
		{"q5", "Motivo de consulta", ""},
	}
	for _, tc := range cases {
		if got := classifyIntakeQuestion(tc.key, tc.label); got != tc.want {
			t.Fatalf("classifyIntakeQuestion(%q, %q) = %q, want %q", tc.key, tc.label, got, tc.want)
		}
	}
}

package repoconfig

import (
	"strings"
	"testing"
)

func TestReviewProviderValidationAndEffective(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{"", true},
		{ReviewProviderCodeRabbit, true},
		{ReviewProviderAgy, true},
		{ReviewProviderOff, true},
		{"AGY", true},
		{"unknown", false},
	} {
		if got := ValidReviewProvider(tc.raw); got != tc.want {
			t.Errorf("ValidReviewProvider(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}

	for _, tc := range []struct {
		name string
		cfg  Config
		want string
	}{
		{"default", Config{}, ReviewProviderCodeRabbit},
		{"legacy coderabbit_off", Config{CodeRabbitOff: true}, ReviewProviderOff},
		{"explicit agy", Config{ReviewProvider: ReviewProviderAgy}, ReviewProviderAgy},
		{"explicit off", Config{ReviewProvider: ReviewProviderOff}, ReviewProviderOff},
		{"explicit coderabbit", Config{ReviewProvider: ReviewProviderCodeRabbit}, ReviewProviderCodeRabbit},
	} {
		if got := tc.cfg.EffectiveReviewProvider(); got != tc.want {
			t.Errorf("%s: EffectiveReviewProvider() = %q, want %q", tc.name, got, tc.want)
		}
	}

	validBase := func() Config {
		return Config{
			Name:               "demo",
			CloneURL:           "https://github.com/o/r.git",
			BaseBranch:         "main",
			BlockingSeverities: []string{"critical", "major"},
			Checks:             []Check{{Name: "test", Command: Command{"go", "test", "./..."}}},
		}
	}

	cfgAgy := validBase()
	cfgAgy.ReviewProvider = ReviewProviderAgy
	if err := cfgAgy.Validate(); err != nil {
		t.Fatalf("Validate(agy) = %v, want nil", err)
	}

	cfgOff := validBase()
	cfgOff.ReviewProvider = ReviewProviderOff
	cfgOff.CodeRabbitOff = true
	if err := cfgOff.Validate(); err != nil {
		t.Fatalf("Validate(off + coderabbit_off) = %v, want nil", err)
	}

	cfgBad := validBase()
	cfgBad.ReviewProvider = "bogus"
	if err := cfgBad.Validate(); err == nil || !strings.Contains(err.Error(), "review_provider") {
		t.Fatalf("Validate(bogus) = %v, want review_provider error", err)
	}

	cfgContradict := validBase()
	cfgContradict.ReviewProvider = ReviewProviderCodeRabbit
	cfgContradict.CodeRabbitOff = true
	if err := cfgContradict.Validate(); err == nil || !strings.Contains(err.Error(), "coderabbit_off") {
		t.Fatalf("Validate(coderabbit + coderabbit_off) = %v, want contradiction error", err)
	}
}

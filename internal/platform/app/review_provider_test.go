package app

import (
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

func TestRepoOverrideReviewProvider(t *testing.T) {
	t.Parallel()
	var empty RepoOverride
	if got := empty.EffectiveReviewProvider(); got != repoconfig.ReviewProviderCodeRabbit {
		t.Fatalf("empty.EffectiveReviewProvider() = %q, want coderabbit", got)
	}
	if empty.IsSetUp() {
		t.Fatal("empty.IsSetUp() = true, want false")
	}

	ovAgy := RepoOverride{Repo: "demo", ReviewProvider: repoconfig.ReviewProviderAgy}
	if got := ovAgy.EffectiveReviewProvider(); got != repoconfig.ReviewProviderAgy {
		t.Fatalf("ovAgy.EffectiveReviewProvider() = %q, want agy", got)
	}
	if !ovAgy.IsSetUp() {
		t.Fatal("ovAgy.IsSetUp() = false, want true")
	}
	cfg := ovAgy.ApplyTo(repoconfig.Config{Name: "demo"})
	if cfg.ReviewProvider != repoconfig.ReviewProviderAgy {
		t.Fatalf("ApplyTo ReviewProvider = %q, want agy", cfg.ReviewProvider)
	}

	ovOff := RepoOverride{Repo: "demo", CodeRabbitOff: true}
	if got := ovOff.EffectiveReviewProvider(); got != repoconfig.ReviewProviderOff {
		t.Fatalf("ovOff.EffectiveReviewProvider() = %q, want off", got)
	}
}

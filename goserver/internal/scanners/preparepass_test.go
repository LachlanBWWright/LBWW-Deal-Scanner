package scanners

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestPreparePassHonoursSkipSentinel(t *testing.T) {
	r := &Runner{betweenPasses: func(context.Context) error {
		return fmt.Errorf("low disk: %w", ErrPassSkipped)
	}}
	if r.preparePass(context.Background()) {
		t.Fatal("preparePass() = true, want false when the hook skips the pass")
	}
}

func TestPreparePassProceedsAfterOrdinaryHookError(t *testing.T) {
	r := &Runner{betweenPasses: func(context.Context) error {
		return errors.New("retention failed")
	}}
	if !r.preparePass(context.Background()) {
		t.Fatal("preparePass() = false, want true for an ordinary maintenance error")
	}
}

func TestPreparePassWithoutHookProceeds(t *testing.T) {
	r := &Runner{}
	if !r.preparePass(context.Background()) {
		t.Fatal("preparePass() = false, want true with no hook")
	}
}

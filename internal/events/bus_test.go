package events

import (
	"context"
	"errors"
	"testing"

	"github.com/syhgorath/agatha/internal/events/types"
)

func TestPublishDeliversToAllSubscribersAndJoinsErrors(t *testing.T) {
	b := NewBus()
	var got []string
	b.Subscribe(types.KindStateChanged, func(context.Context, types.Envelope) error {
		got = append(got, "a")
		return errors.New("a failed")
	})
	b.Subscribe(types.KindStateChanged, func(context.Context, types.Envelope) error {
		got = append(got, "b")
		return nil
	})
	b.Subscribe(types.KindToolCallRequested, func(context.Context, types.Envelope) error {
		got = append(got, "other")
		return nil
	})

	err := b.Publish(context.Background(), types.Envelope{Kind: types.KindStateChanged})
	if err == nil || err.Error() != "a failed" {
		t.Fatalf("err = %v", err)
	}
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("delivered to %v", got)
	}
	if err := b.Publish(context.Background(), types.Envelope{Kind: types.KindContextCompacted}); err != nil {
		t.Fatalf("no subscribers: %v", err)
	}
}

package awsauth

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"charm.land/fantasy/v2/adapters/bedrock"
	"github.com/aws/aws-sdk-go-v2/config"
)

// Requests waiting for another's stalled credential load blocked on a mutex
// whatever their context said.
func TestLazyWaiterHonorsContext(t *testing.T) {
	t.Setenv(bedrock.EnvAPIKey, "")
	a := Lazy(Config{})
	loading, release := make(chan struct{}), make(chan struct{})
	a.lazy.load = func(context.Context, Config, ...func(*config.LoadOptions) error) (*Auth, error) {
		close(loading)
		<-release
		return &Auth{bearer: "k"}, nil
	}
	authorize := func(ctx context.Context) error {
		req, _ := http.NewRequest(http.MethodPost, "https://example.com/", nil)
		return a.Authorize(ctx, req, nil)
	}
	first := make(chan error, 1)
	go func() { first <- authorize(context.Background()) }()
	<-loading

	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(10*time.Millisecond, cancel)
	waiter := make(chan error, 1)
	go func() { waiter <- authorize(ctx) }()
	select {
	case err := <-waiter:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("waiter: %v", err)
		}
	case <-time.After(5 * time.Second): // only bounds a hang
		t.Error("waiter blocked after cancel")
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

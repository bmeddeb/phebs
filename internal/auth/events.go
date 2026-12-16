package auth

import (
	"context"
	"log"

	"github.com/bmeddeb/phebs/internal/store"
)

// AuditRecorder fills missing actor fields from the authenticated principal.
// Auth handlers may already know the actor before a session exists.
func AuditRecorder(st store.AuditStore) func(context.Context, store.AuditEvent) {
	return func(ctx context.Context, event store.AuditEvent) {
		if principal, ok := PrincipalFromContext(ctx); ok {
			if event.ActorID == "" && principal.User != nil {
				event.ActorID, event.ActorEmail = principal.User.ID, principal.User.Email
			}
			if event.APIKeyID == "" {
				event.APIKeyID = principal.APIKeyID
			}
			if event.AuthMethod == "" {
				event.AuthMethod = principal.AuthMethod
			}
		}
		// The action already completed; a client disconnect must not lose it.
		if err := st.AppendAuditEvent(context.WithoutCancel(ctx), event); err != nil {
			log.Printf("audit: %v", err)
		}
	}
}

// UsageRecorder attributes a completed search using only account and key IDs.
func UsageRecorder(st store.AnalyticsStore) func(context.Context, store.UsageEvent) {
	return func(ctx context.Context, event store.UsageEvent) {
		if principal, ok := PrincipalFromContext(ctx); ok {
			if principal.User != nil {
				event.ActorID = principal.User.ID
			}
			event.APIKeyID = principal.APIKeyID
		}
		if err := st.RecordUsageEvent(context.WithoutCancel(ctx), event); err != nil {
			log.Printf("usage event: %v", err)
		}
	}
}

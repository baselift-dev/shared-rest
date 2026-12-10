package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/verdent/shared-rest/internal/multiproject"
)

func (s *Server) StartSchemaCacheListener(ctx context.Context, registry *multiproject.Registry) error {
	if !s.cfg.DBChannelEnabled {
		return nil
	}
	dsn, err := s.schemaReloadListenerDSN(registry)
	if err != nil {
		return err
	}
	go s.schemaReloadListenLoop(ctx, dsn)
	return nil
}

func (s *Server) schemaReloadListenerDSN(registry *multiproject.Registry) (string, error) {
	if s.cfg.DBChannelDSN != "" {
		return s.cfg.DBChannelDSN, nil
	}
	if s.cfg.DefaultProjectRef == "" {
		return "", errors.New("DB_CHANNEL_DSN or DEFAULT_PROJECT_REF is required when DB_CHANNEL_ENABLED=true")
	}
	project, err := registry.Resolve(s.cfg.DefaultProjectRef)
	if err != nil {
		return "", err
	}
	return project.DSN, nil
}

func (s *Server) schemaReloadListenLoop(ctx context.Context, dsn string) {
	backoff := time.Second
	for ctx.Err() == nil {
		if err := s.schemaReloadListenOnce(ctx, dsn); err != nil && ctx.Err() == nil {
			cleared := s.clearSchemaCaches()
			slog.Warn("schema cache db-channel listener failed; cleared schema caches before retry", "channel", s.cfg.DBChannel, "cleared", cleared, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (s *Server) schemaReloadListenOnce(ctx context.Context, dsn string) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "listen "+pgx.Identifier{s.cfg.DBChannel}.Sanitize()); err != nil {
		return err
	}
	slog.Info("schema cache db-channel listener started", "channel", s.cfg.DBChannel)
	for ctx.Err() == nil {
		notification, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		switch schemaReloadPayloadAction(notification.Payload) {
		case schemaReloadPayloadReloadSchema:
			cleared := s.clearSchemaCaches()
			slog.Info("schema cache reloaded from db-channel notification", "channel", s.cfg.DBChannel, "payload", notification.Payload, "cleared", cleared)
		case schemaReloadPayloadReloadConfig:
			slog.Info("db-channel reload config notification ignored", "channel", s.cfg.DBChannel, "payload", notification.Payload)
		case schemaReloadPayloadIgnore:
			slog.Debug("db-channel notification ignored", "channel", s.cfg.DBChannel, "payload", notification.Payload)
		}
	}
	return ctx.Err()
}

type schemaReloadPayload int

const (
	schemaReloadPayloadIgnore schemaReloadPayload = iota
	schemaReloadPayloadReloadSchema
	schemaReloadPayloadReloadConfig
)

func schemaReloadPayloadAction(payload string) schemaReloadPayload {
	switch payload {
	case "", "reload schema":
		return schemaReloadPayloadReloadSchema
	case "reload config":
		return schemaReloadPayloadReloadConfig
	default:
		return schemaReloadPayloadIgnore
	}
}

package notify

import (
	"context"
	"log/slog"
)

// logNotifier writes notifications to the log at warn level; it never fails.
type logNotifier struct {
	log     *slog.Logger
	channel string
}

func (l *logNotifier) Send(ctx context.Context, m Message) error {
	l.log.WarnContext(ctx, "notification", "channel", l.channel, "kind", m.Kind, "target", m.Target, "text", m.Body)
	return nil
}

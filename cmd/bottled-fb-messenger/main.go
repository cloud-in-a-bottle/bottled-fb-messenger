package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rs/zerolog"
	zlog "github.com/rs/zerolog/log"

	"github.com/cloud-in-a-bottle/bottled-bridge-core/bridge"
	"github.com/cloud-in-a-bottle/bottled-bridge-core/config"
	"github.com/cloud-in-a-bottle/bottled-bridge-core/events"
	"github.com/cloud-in-a-bottle/bottled-bridge-core/files"
	"github.com/cloud-in-a-bottle/bottled-bridge-core/store"
	"github.com/cloud-in-a-bottle/bottled-bridge-core/web"

	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/importer"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/messenger"
	"github.com/cloud-in-a-bottle/bottled-fb-messenger/internal/static"
)

const listenAddr = ":8080"

func main() {
	// Info, not the zerolog default of everything: debug and trace logs include message contents and every request.
	log := zerolog.New(zerolog.ConsoleWriter{Out: os.Stdout, TimeFormat: time.DateTime, NoColor: true}).
		Level(zerolog.InfoLevel).With().Timestamp().Logger()
	// mautrix-meta's Lightspeed parser logs through zerolog's global logger, warning about every field whose type
	// Meta has changed ("Failed to set int64") and every dependency it skips: hundreds of lines per sync about data
	// the connector doesn't use. Keep only its errors.
	zlog.Logger = log.Level(zerolog.ErrorLevel)
	if err := run(log); err != nil {
		log.Fatal().Err(err).Msg("Exiting")
	}
}

func run(log zerolog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()
	fs, err := files.New(cfg.AttachmentsDir())
	if err != nil {
		return err
	}
	broker := events.NewBroker()
	opts, err := messenger.Options()
	if err != nil {
		return err
	}
	svc, err := bridge.New(opts, cfg.BridgeDBPath, st, fs, broker, log)
	if err != nil {
		return err
	}
	handler, err := web.New(web.Options{
		Config: cfg, Service: svc, Store: st, Files: fs, Broker: broker, Branding: messenger.Branding, Static: static.FS,
		Log: log, Messaging: &messenger.Messaging,
	})
	if err != nil {
		return err
	}
	imports, err := importer.NewManager(cfg.ImportsDir(), st, fs, broker, importChats{svc}, log.With().Str("component", "import").Logger())
	if err != nil {
		return err
	}
	imports.Routes(handler)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{
		Addr:    listenAddr,
		Handler: handler,
		// Ends open event streams on shutdown.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.ListenAndServe()
	}()
	log.Info().Str("addr", listenAddr).Msg("Serving")
	if err = svc.Start(ctx); err != nil {
		return err
	}

	select {
	case <-ctx.Done():
	case err = <-serveErr:
		return err
	}
	log.Info().Msg("Shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)
	svc.Stop()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// importChats lets the importer search Messenger and open chats through the service.
type importChats struct {
	svc *bridge.Service
}

func (c importChats) SearchPeople(ctx context.Context, name string) ([]importer.PersonOption, error) {
	found, err := c.svc.SearchPeople(ctx, name)
	if err != nil {
		return nil, err
	}
	out := make([]importer.PersonOption, len(found))
	for i, p := range found {
		out[i] = importer.PersonOption{RemoteID: p.RemoteID, Name: p.Name, Source: "search", HasChat: p.HasChat, IsContact: p.IsContact, Context: p.Context}
	}
	return out, nil
}

func (c importChats) StartChat(ctx context.Context, remoteID string) (int64, error) {
	return c.svc.StartChatWithPerson(ctx, remoteID)
}

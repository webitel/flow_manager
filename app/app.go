package app

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"

	"github.com/webitel/engine/pkg/wbt"
	"github.com/webitel/storage/pkg/sysurl"
	"github.com/webitel/webitel-go-kit/infra/health"
	healthhttp "github.com/webitel/webitel-go-kit/infra/health/http"
	"github.com/webitel/webitel-go-kit/infra/health/sdnotify"
	"github.com/webitel/webitel-go-kit/infra/httpproxy"
	otelhealth "github.com/webitel/webitel-go-kit/infra/otel/instrumentation/health"
	otelsdk "github.com/webitel/webitel-go-kit/infra/otel/sdk"
	"github.com/webitel/webitel-go-kit/pkg/logging/redact"
	"github.com/webitel/webitel-go-kit/pkg/presign"
	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/app/bots_client"
	"github.com/webitel/flow_manager/app/cc"
	"github.com/webitel/flow_manager/app/meeting"
	"github.com/webitel/flow_manager/cases"
	"github.com/webitel/flow_manager/gen/contacts"
	"github.com/webitel/flow_manager/gen/engine"
	"github.com/webitel/flow_manager/gen/kb"
	"github.com/webitel/flow_manager/model"
	"github.com/webitel/flow_manager/mq"
	"github.com/webitel/flow_manager/mq/rabbit"
	"github.com/webitel/flow_manager/providers/channel"
	"github.com/webitel/flow_manager/providers/email"
	"github.com/webitel/flow_manager/providers/emailevent"
	"github.com/webitel/flow_manager/providers/fs"
	"github.com/webitel/flow_manager/providers/grpc"
	"github.com/webitel/flow_manager/providers/im"
	"github.com/webitel/flow_manager/store"
	"github.com/webitel/flow_manager/store/cachelayer"
	sqlstore "github.com/webitel/flow_manager/store/pg_store"

	_ "github.com/mbobakov/grpc-consul-resolver"
	// -------------------- plugin(s) -------------------- //
	_ "github.com/webitel/webitel-go-kit/infra/otel/sdk/log/otlp"
	_ "github.com/webitel/webitel-go-kit/infra/otel/sdk/log/stdout"
	_ "github.com/webitel/webitel-go-kit/infra/otel/sdk/metric/otlp"
	_ "github.com/webitel/webitel-go-kit/infra/otel/sdk/metric/prometheus"
	_ "github.com/webitel/webitel-go-kit/infra/otel/sdk/metric/stdout"
	_ "github.com/webitel/webitel-go-kit/infra/otel/sdk/trace/otlp"
	_ "github.com/webitel/webitel-go-kit/infra/otel/sdk/trace/stdout"
)

type FlowManager struct {
	log           *wlog.Logger
	id            string
	config        *model.Config
	cluster       *cluster
	Store         store.Store
	ExternalStore *cachelayer.ExternalStoreManager

	grpcServer    model.NetServer
	mailServer    model.Server
	eslServer     model.NetServer
	channelServer model.Server
	httpServer    model.NetServer
	imServer      model.Server
	// emailEventServer is nil unless email_events is enabled.
	emailEventServer model.Server

	schemaCache model.ObjectCache
	chatManager *grpc.ChatManager
	storage     *storageClient
	cases       *cases.Api
	meeting     *meeting.Client

	timezoneList map[int]*time.Location
	cc           cc.CCManager

	stop    chan struct{}
	stopped chan struct{}

	eventQueue mq.MQ

	CallRouter    model.Router
	GRPCRouter    model.Router
	EmailRouter   model.Router
	ChatRouter    model.Router
	FormRouter    model.Router
	ChannelRouter model.Router
	WebHookRouter model.Router
	IMRouter      model.Router

	callWatcher *callWatcher
	cert        presign.PreSign
	listWatcher *listWatcher

	userNotificationWatcher *userNotificationWatcher

	cacheStore map[CacheType]cachelayer.CacheStore

	//------------- Contacts GRPC Client -------------//
	contacts            *wbt.Client[contacts.ContactsClient]
	contactPhoneNumbers *wbt.Client[contacts.PhonesClient]
	contactVariables    *wbt.Client[contacts.VariablesClient]

	engineCallCli     *wbt.Client[engine.CallServiceClient]
	engineFeedbackCli *wbt.Client[engine.FeedbackServiceClient]
	kbRetrieval       *wbt.Client[kb.RetrievalClient]
	AiBots            *bots_client.Client

	ProxyManager   *httpproxy.Manager
	proxyWatchStop context.CancelFunc

	ctx              context.Context
	otelShutdownFunc otelsdk.ShutdownFunc
	cbr              *CallbackResolver
	health           *health.Registry
}

func NewFlowManager() (outApp *FlowManager, outErr error) {
	config, err := loadConfig()
	if err != nil {
		return nil, err
	}

	fm := &FlowManager{
		config:      config,
		id:          fmt.Sprintf("%s-%s", model.AppServiceName, config.Id),
		schemaCache: model.NewLruWithParams(model.SchemaCacheSize, "schema", model.SchemaCacheExpire, ""),
		stop:        make(chan struct{}),
		stopped:     make(chan struct{}),
		ctx:         context.Background(),
		cbr:         NewCallbackResolver(),
	}

	logConfig := &wlog.LoggerConfiguration{
		EnableConsole: config.Log.Console,
		ConsoleJson:   false,
		ConsoleLevel:  config.Log.Lvl,
	}

	if config.Log.File != "" {
		logConfig.FileLocation = config.Log.File
		logConfig.EnableFile = true
		logConfig.FileJson = true
		logConfig.FileLevel = config.Log.Lvl
	}

	if config.Log.Otel {
		// TODO
		logConfig.EnableExport = true
		fm.otelShutdownFunc, err = otelsdk.Configure(
			fm.ctx,
			otelsdk.WithResource(resource.NewSchemaless(
				semconv.ServiceName(model.AppServiceName),
				semconv.ServiceVersion(model.CurrentVersion),
				semconv.ServiceInstanceID(fm.id),
				semconv.ServiceNamespace("webitel"),
			)),
		)
		if err != nil {
			return nil, err
		}
	}

	redact.SetPolicy(redact.Policy{Off: config.Log.Redact != nil && !*config.Log.Redact})
	fm.log = wlog.NewLogger(logConfig)

	fm.callWatcher = NewCallWatcher(fm)
	fm.listWatcher = NewListWatcher(fm)
	fm.userNotificationWatcher = NewUserNotificationWatcher(fm)

	wlog.RedirectStdLog(fm.log)
	wlog.InitGlobalLogger(fm.log)

	slogLog := slog.New(wlog.NewSlogHandler(fm.log))

	var healthMetrics *otelhealth.Transport
	if config.Log.Otel {
		healthMetrics = otelhealth.NewTransport()
	}

	fm.health = health.New(health.DefaultConfig(), slogLog,
		health.WithTransport(sdnotify.New(
			sdnotify.WithLogger(slogLog),
			sdnotify.WithStartTimeout(time.Duration(config.Health.StartTimeout)*time.Second),
		)),
		health.WithTransport(healthhttp.NewServer(config.Health.Address, healthhttp.WithLogger(slogLog))),
		health.WithTransport(healthMetrics),
	)
	if err := fm.health.Start(fm.ctx); err != nil {
		return nil, fmt.Errorf("unable to start health registry: %w", err)
	}

	if config.ExternalSQLSettings.Enabled {
		opts := []cachelayer.ExternalStoreManagerOption{
			cachelayer.WithWriteOperationsEnabled(config.ExternalSQLSettings.SQLiteWriteEnabled),
			cachelayer.WithLogger(fm.log.With(wlog.Namespace("external_sql"))),
		}

		if err := config.ExternalSQLSettings.Prepare(); err != nil {
			fm.log.Warn("sqlite is disabled: invalid sandbox directory", wlog.Err(err))
		} else {
			opts = append(opts, cachelayer.WithSQLiteSandboxDir(config.ExternalSQLSettings.SQLiteSandboxRootDirectory))
		}

		fm.ExternalStore = cachelayer.NewExternalStoreManager(opts...)
	}

	// Bind http.DefaultTransport to the proxy manager before any outbound
	// client is built, so every default-transport call site follows the
	// watched proxy settings without a restart.
	fm.ProxyManager = httpproxy.NewManager(httpproxy.WithLogger(slogLog))
	if err := fm.ProxyManager.HookDefaultTransport(); err != nil {
		return nil, err
	}

	watchCtx, watchCancel := context.WithCancel(fm.ctx)
	fm.proxyWatchStop = watchCancel

	// NewFlowManager has no deferred Shutdown, so release the watcher
	// ourselves when a later initialization step fails.
	defer func() {
		if outErr != nil {
			watchCancel()
		}
	}()

	go func() {
		// WatchFile logs its own setup failures; empty path keeps
		// environment-based settings.
		_ = fm.ProxyManager.WatchFile(watchCtx, config.ProxyConfigFile)
	}()

	wlog.Info(fmt.Sprintf("version: %s", Version()))
	wlog.Info("server is initializing...")

	// failfast: load sqlstore/cryptostore environment configuration
	if err = sqlstore.CryptoInit(); err != nil {
		// wlog.Error("crypto: configuration failed", wlog.Err(err))
		return nil, err
	}

	sqlSupplier := sqlstore.NewSqlSupplier(fm.Config().SqlSettings)
	fm.Store = store.NewLayeredStore(sqlSupplier)

	fm.cluster = NewCluster(fm)

	fm.cacheStore = map[CacheType]cachelayer.CacheStore{}
	fm.cacheStore[Memory] = cachelayer.NewMemoryCache(&cachelayer.MemoryCacheConfig{Size: 10000, DefaultExpiry: 10000})
	var redisCache *cachelayer.RedisCache
	if config.RedisSettings.IsValid() {
		storage, err := cachelayer.NewRedisCache(config.RedisSettings.Host, config.RedisSettings.Port, config.RedisSettings.Password, config.RedisSettings.Database)
		if err != nil {
			outErr = err
			return outApp, outErr
		}
		fm.cacheStore[Redis] = storage
		redisCache = storage
	}
	fm.chatManager = grpc.NewChatManager()

	grpcSrv := grpc.NewServer(&grpc.Config{
		Host:     fm.Config().Grpc.Host,
		Port:     fm.Config().Grpc.Port,
		NodeName: fm.id,
	}, fm.chatManager, fm.Callback())

	fm.storage, outErr = NewStorageClient(fm.Config().DiscoverySettings.Url)
	if outErr != nil {
		return nil, outErr
	}

	fm.cases, outErr = cases.NewClient(fm.Config().DiscoverySettings.Url)
	if outErr != nil {
		return nil, outErr
	}

	fm.AiBots = bots_client.New(fm.Config().DiscoverySettings.Url)
	if outErr = fm.AiBots.Start(); outErr != nil {
		return nil, outErr
	}

	fm.meeting = meeting.New(fm.Config().DiscoverySettings.Url)
	if outErr = fm.meeting.Start(); outErr != nil {
		return nil, outErr
	}

	mac, err := presign.NewMAC()
	if err != nil {
		return nil, fmt.Errorf("sys url signer: %w", err)
	}
	sysURL, err := sysurl.NewBuilder(mac)
	if err != nil {
		return nil, err
	}

	fm.grpcServer = grpcSrv
	fm.eslServer = fs.NewServer(&fs.Config{
		Host:           fm.Config().Esl.Host,
		Port:           fm.Config().Esl.Port,
		RecordResample: fm.Config().Record.Sample,
		SysURL:         sysURL,
	})
	fm.mailServer = email.New(fm.storage, fm.Store.Email(), fm.Config().DebugImap)
	if config.EmailEvents.Enabled {
		srv, err := emailevent.NewServer(fm.id, config.EmailEvents, config.MQSettings.Url, fm.Store.EmailEvent(), fm, fm, fm.log, config.Log.Otel)
		if err != nil {
			return nil, err
		}
		fm.emailEventServer = srv
	}
	fm.eventQueue = mq.NewMQ(rabbit.NewRabbitMQ(fm.Config().MQSettings, fm.id))
	go fm.listenSystemSettingsEvents(fm.eventQueue.ConsumeSystemSettingsEvents())
	fm.channelServer = channel.New(fm.eventQueue.ConsumeExec())

	t, err := LoadTlsCreds(config.Tls)
	if err != nil {
		return nil, err
	}
	fm.imServer = im.NewServer(
		fm.id,
		fm.Config().DiscoverySettings.Url,
		fm.eventQueue.ConsumeIM(),
		fm.log,
		t,
		fm.Store.Session(),
	)

	if err := fm.RegisterServers(); err != nil {
		outErr = err
		return outApp, outErr
	}

	fm.health.Critical(health.SystemGRPC, health.ListenerCheck(fm.grpcServer.Listener()))
	fm.health.Critical("esl", health.ListenerCheck(fm.eslServer.Listener()))
	if fm.httpServer != nil {
		fm.health.Critical(health.SystemHTTP, health.ListenerCheck(fm.httpServer.Listener()))
	}
	fm.health.Informational(health.SystemPostgreSQL, sqlSupplier.Ping)
	fm.health.Informational(health.SystemRabbitMQ, fm.eventQueue.Ping)
	if redisCache != nil {
		fm.health.Informational(health.SystemRedis, redisCache.Ping)
	}

	if err = fm.cluster.Start(); err != nil {
		return nil, err
	}

	if err := fm.chatManager.Start(fm.cluster.discovery); err != nil {
		outErr = err
		return outApp, outErr
	}

	// todo fixme
	if err := grpcSrv.Cluster(fm.cluster.discovery); err != nil {
		outErr = err
		return outApp, outErr
	}

	if config.PreSignedCertificateLocation != "" {
		if fm.cert, err = presign.NewPreSignChain(config.PreSignedCertificateLocation); err != nil {
			return nil, err
		}
	}

	fm.cc = cc.NewCCManager(config.DiscoverySettings.Url, fm.eventQueue.ConsumeCCEvents())

	if err = fm.cc.Start(); err != nil {
		return nil, err
	}
	if err := fm.InitCacheTimezones(); err != nil {
		return nil, err
	}

	if fm.contacts, err = wbt.NewClient(config.DiscoverySettings.Url, wbt.WebitelServiceName, contacts.NewContactsClient); err != nil {
		return nil, err
	}
	if fm.contactPhoneNumbers, err = wbt.NewClient(config.DiscoverySettings.Url, wbt.WebitelServiceName, contacts.NewPhonesClient); err != nil {
		return nil, err
	}
	if fm.contactVariables, err = wbt.NewClient(config.DiscoverySettings.Url, wbt.WebitelServiceName, contacts.NewVariablesClient); err != nil {
		return nil, err
	}

	if fm.engineCallCli, err = wbt.NewClient(config.DiscoverySettings.Url, wbt.EngineServiceName, engine.NewCallServiceClient); err != nil {
		return nil, err
	}

	if fm.engineFeedbackCli, err = wbt.NewClient(config.DiscoverySettings.Url, wbt.EngineServiceName, engine.NewFeedbackServiceClient); err != nil {
		return nil, err
	}

	if fm.kbRetrieval, err = newKBRetrieval(config.DiscoverySettings.Url, t); err != nil {
		return nil, err
	}

	return fm, outErr
}

func (f *FlowManager) Shutdown() {
	wlog.Info("stopping Server...")

	// Not ready first (Shutdown below drains again, a no-op); then email Flows, which still need
	// the listener, discovery and call_center, stop alongside the drain hold within TimeoutStopSec.
	if f.health != nil {
		f.health.Drain()
	}

	emailStopped := make(chan struct{})
	go func() {
		defer close(emailStopped)

		if f.emailEventServer != nil {
			f.emailEventServer.Stop()
		}
	}()

	if f.health != nil {
		ctx, cancel := context.WithTimeout(context.Background(),
			time.Duration(f.Config().Health.StopTimeout)*time.Second)

		if err := f.health.Shutdown(ctx); err != nil {
			f.log.Error(fmt.Sprintf("health shutdown: %s", err.Error()), wlog.Err(err))
		}

		cancel()
	}

	<-emailStopped

	if f.proxyWatchStop != nil {
		f.proxyWatchStop()
	}

	if f.cluster != nil {
		f.cluster.Stop()
	}

	if f.callWatcher != nil {
		f.callWatcher.Stop()
	}

	if f.listWatcher != nil {
		f.listWatcher.Stop()
	}

	if f.userNotificationWatcher != nil {
		f.userNotificationWatcher.Stop()
	}

	if f.cc != nil {
		f.cc.Stop()
	}

	if f.chatManager != nil {
		f.chatManager.Stop()
	}

	if f.AiBots != nil {
		f.AiBots.Stop()
	}

	if f.meeting != nil {
		f.meeting.Stop()
	}

	close(f.stop)
	<-f.stopped
	f.StopServers()

	if f.otelShutdownFunc != nil {
		f.otelShutdownFunc(f.ctx)
	}
}

func (f *FlowManager) Log() *wlog.Logger {
	return f.log
}

func (f *FlowManager) Callback() *CallbackResolver {
	return f.cbr
}

// ImVoip resolves IM contacts to the SIP route ; nil when the IM server is not configured.
func (f *FlowManager) ImVoip() model.ImVoipResolver {
	r, _ := f.imServer.(model.ImVoipResolver)
	return r
}

func (f *FlowManager) Meeting() *meeting.Client {
	return f.meeting
}

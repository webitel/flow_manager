package sqlstore

import (
	"context"
	dbsql "database/sql"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/oauth2"

	"github.com/lib/pq"
	"github.com/webitel/flow_manager/store"

	"github.com/go-gorp/gorp"

	"sync/atomic"

	"github.com/webitel/flow_manager/model"
	"github.com/webitel/webitel-go-kit/pkg/logging/redact"
	"github.com/webitel/wlog"
)

const (
	DB_PING_ATTEMPTS     = 18
	DB_PING_TIMEOUT_SECS = 10
)

const (
	EXIT_CREATE_TABLE = 100
	EXIT_DB_OPEN      = 101
	EXIT_PING         = 102
	EXIT_NO_DRIVER    = 103
)

type SqlSupplierOldStores struct {
	call          store.CallStore
	schema        store.SchemaStore
	callRouting   store.CallRoutingStore
	endpoint      store.EndpointStore
	email         store.EmailStore
	emailEvent    store.EmailEventStore
	media         store.MediaStore
	calendar      store.CalendarStore
	list          store.ListStore
	chat          store.ChatStore
	queue         store.QueueStore
	member        store.MemberStore
	user          store.UserStore
	log           store.LogStore
	file          store.FileStore
	webHook       store.WebHookStore
	sysSettings   store.SystemcSettings
	socketSession store.SocketSessionStore
	session       store.SessionStore

	userNotification store.UserNotificationStore
}

type SqlSupplier struct {
	rrCounter      int64
	srCounter      int64
	master         *gorp.DbMap
	replicas       []*gorp.DbMap
	searchReplicas []*gorp.DbMap
	oldStores      SqlSupplierOldStores
	settings       *model.SqlSettings
	lockedToMaster bool
}

func NewSqlSupplier(settings model.SqlSettings) *SqlSupplier {
	supplier := &SqlSupplier{
		rrCounter: 0,
		srCounter: 0,
		settings:  &settings,
	}
	supplier.initConnection()

	supplier.oldStores.call = NewSqlCallStore(supplier)
	supplier.oldStores.schema = NewSqlSchemaStore(supplier)
	supplier.oldStores.callRouting = NewSqlCallRoutingStore(supplier)
	supplier.oldStores.endpoint = NewSqlEndpointStore(supplier)
	supplier.oldStores.email = NewSqlEmailStore(supplier)
	supplier.oldStores.emailEvent = NewSqlEmailEventStore(supplier)
	supplier.oldStores.media = NewSqlMediaStore(supplier)
	supplier.oldStores.calendar = NewSqlCalendarStore(supplier)
	supplier.oldStores.list = NewSqlListStore(supplier)
	supplier.oldStores.chat = NewSqlChatStore(supplier)
	supplier.oldStores.queue = NewSqlQueueStore(supplier)
	supplier.oldStores.member = NewSqlMemberStore(supplier)
	supplier.oldStores.user = NewSqlUserStore(supplier)
	supplier.oldStores.log = NewSqlLogStore(supplier)
	supplier.oldStores.file = NewSqlFileStore(supplier)
	supplier.oldStores.webHook = NewSqlWebHookStore(supplier)
	supplier.oldStores.sysSettings = NewSqlSysSettingsStore(supplier)
	supplier.oldStores.socketSession = NewSQLSocketSessionStore(supplier)
	supplier.oldStores.session = NewSQLSessionStore(supplier)
	supplier.oldStores.userNotification = NewSqlUserNotificationStore(supplier)

	err := supplier.GetMaster().CreateTablesIfNotExists()
	if err != nil {
		wlog.Critical(fmt.Sprintf("error creating database tables: %v", err))
		time.Sleep(time.Second)
		os.Exit(EXIT_CREATE_TABLE)
	}

	return supplier
}

func (ss *SqlSupplier) GetAllConns() []*gorp.DbMap {
	all := make([]*gorp.DbMap, len(ss.replicas)+1)
	copy(all, ss.replicas)
	all[len(ss.replicas)] = ss.master
	return all
}

func setupConnection(con_type string, dataSource string, settings *model.SqlSettings) *gorp.DbMap {
	db, err := dbsql.Open(*settings.DriverName, dataSource)
	if err != nil {
		wlog.Critical(fmt.Sprintf("failed to open SQL connection to err:%v", err.Error()))
		time.Sleep(time.Second)
		os.Exit(EXIT_DB_OPEN)
	}

	for i := 0; i < DB_PING_ATTEMPTS; i++ {
		wlog.Info(fmt.Sprintf("pinging SQL %v database", con_type))
		ctx, cancel := context.WithTimeout(context.Background(), DB_PING_TIMEOUT_SECS*time.Second)
		defer cancel()
		err = db.PingContext(ctx)
		if err == nil {
			break
		} else {
			if i == DB_PING_ATTEMPTS-1 {
				wlog.Critical(fmt.Sprintf("failed to ping DB, server will exit err=%v", err))
				time.Sleep(time.Second)
				os.Exit(EXIT_PING)
			} else {
				wlog.Error(fmt.Sprintf("failed to ping DB retrying in %v seconds err=%v", DB_PING_TIMEOUT_SECS, err))
				time.Sleep(DB_PING_TIMEOUT_SECS * time.Second)
			}
		}
	}

	db.SetMaxIdleConns(*settings.MaxIdleConns)
	db.SetMaxOpenConns(*settings.MaxOpenConns)
	db.SetConnMaxLifetime(time.Duration(*settings.ConnMaxLifetimeMilliseconds) * time.Millisecond)

	var dbmap *gorp.DbMap

	if *settings.DriverName == model.DATABASE_DRIVER_POSTGRES {
		dbmap = &gorp.DbMap{Db: db, TypeConverter: typeConverter{}, Dialect: &PostgresJSONDialect{}}
	} else {
		wlog.Critical("failed to create dialect specific driver")
		time.Sleep(time.Second)
		os.Exit(EXIT_NO_DRIVER)
	}

	if settings.Trace {
		dbmap.TraceOn("", &sqlLogger{log: wlog.GlobalLogger().With(wlog.Namespace("sql"))})
	}

	return dbmap
}

type sqlLogger struct {
	log *wlog.Logger
}

func (l *sqlLogger) Printf(_ string, v ...any) {
	l.log.Debug("sql query",
		wlog.String("query", fmt.Sprint(v[1])),
		wlog.String("parameters", redact.ArgsText(fmt.Sprint(v[2]))),
		wlog.Any("duration", v[3]),
	)
}

func (s *SqlSupplier) initConnection() {
	s.master = setupConnection("master", *s.settings.DataSource, s.settings)

	if len(s.settings.DataSourceReplicas) > 0 {
		s.replicas = make([]*gorp.DbMap, len(s.settings.DataSourceReplicas))
		for i, replica := range s.settings.DataSourceReplicas {
			s.replicas[i] = setupConnection(fmt.Sprintf("replica-%v", i), replica, s.settings)
		}
	}
}

func (ss *SqlSupplier) GetMaster() *gorp.DbMap {
	return ss.master
}

func (ss *SqlSupplier) Ping(ctx context.Context) error {
	return ss.master.Db.PingContext(ctx)
}

func (ss *SqlSupplier) GetReplica() *gorp.DbMap {
	if len(ss.settings.DataSourceReplicas) == 0 || ss.lockedToMaster {
		return ss.GetMaster()
	}

	rrNum := atomic.AddInt64(&ss.rrCounter, 1) % int64(len(ss.replicas))
	return ss.replicas[rrNum]
}

func (ss *SqlSupplier) DriverName() string {
	return *ss.settings.DriverName
}

type typeConverter struct{}

func (me typeConverter) ToDb(val interface{}) (interface{}, error) {

	return val, nil
}

func (me typeConverter) FromDb(target interface{}) (gorp.CustomScanner, bool) {
	switch target.(type) {

	case *[]string:
		binder := func(holder, target interface{}) error {
			s, ok := holder.(*[]byte)
			if !ok {
				return errors.New("store.sql.convert_string_array")
			}

			if *s == nil {
				return nil
			}

			var a pq.StringArray

			if err := a.Scan(*s); err != nil {
				return err
			} else {
				*(target).(*[]string) = []string(a)
				return nil
			}
		}
		return gorp.CustomScanner{Holder: &[]byte{}, Target: target, Binder: binder}, true
	// ----- ENCRYPTED ----- //
	case *model.UserPassword:
		{
			cast := func(src, dst any) (err error) {
				data := src.(*[]byte)
				into := dst.(*model.UserPassword)
				return decryptText(into).Scan(*data)
			}
			return gorp.CustomScanner{Holder: new([]byte), Target: target, Binder: cast}, true
		}
	case *model.Variables,
		*model.SmtpPlainAuth,
		*model.SmtSettings,
		**model.MailParams,
		**oauth2.Token:
		{
			cast := func(src, dst any) (err error) {
				data := src.(*[]byte)
				into := dst
				return decryptJSON(into).Scan(*data)
			}
			return gorp.CustomScanner{Holder: new([]byte), Target: target, Binder: cast}, true
		}
	}
	return gorp.CustomScanner{}, false
}

func (ss *SqlSupplier) Call() store.CallStore {
	return ss.oldStores.call
}

func (ss *SqlSupplier) Schema() store.SchemaStore {
	return ss.oldStores.schema
}

func (ss *SqlSupplier) CallRouting() store.CallRoutingStore {
	return ss.oldStores.callRouting
}

func (ss *SqlSupplier) Endpoint() store.EndpointStore {
	return ss.oldStores.endpoint
}

func (ss *SqlSupplier) Email() store.EmailStore {
	return ss.oldStores.email
}

func (ss *SqlSupplier) EmailEvent() store.EmailEventStore {
	return ss.oldStores.emailEvent
}

func (ss *SqlSupplier) Media() store.MediaStore {
	return ss.oldStores.media
}

func (ss *SqlSupplier) Calendar() store.CalendarStore {
	return ss.oldStores.calendar
}

func (ss *SqlSupplier) List() store.ListStore {
	return ss.oldStores.list
}

func (ss *SqlSupplier) Chat() store.ChatStore {
	return ss.oldStores.chat
}

func (ss *SqlSupplier) Queue() store.QueueStore {
	return ss.oldStores.queue
}

func (ss *SqlSupplier) Member() store.MemberStore {
	return ss.oldStores.member
}

func (ss *SqlSupplier) User() store.UserStore {
	return ss.oldStores.user
}

func (ss *SqlSupplier) Log() store.LogStore {
	return ss.oldStores.log
}

func (ss *SqlSupplier) File() store.FileStore {
	return ss.oldStores.file
}

func (ss *SqlSupplier) WebHook() store.WebHookStore {
	return ss.oldStores.webHook
}

func (ss *SqlSupplier) SystemcSettings() store.SystemcSettings {
	return ss.oldStores.sysSettings
}

func (ss *SqlSupplier) SocketSession() store.SocketSessionStore {
	return ss.oldStores.socketSession
}

func (ss *SqlSupplier) Session() store.SessionStore {
	return ss.oldStores.session
}

func (ss *SqlSupplier) UserNotification() store.UserNotificationStore {
	return ss.oldStores.userNotification
}

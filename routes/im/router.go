package im

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"time"

	"github.com/webitel/flow_manager/app"
	"github.com/webitel/flow_manager/flow"
	"github.com/webitel/flow_manager/model"
	"github.com/webitel/wlog"
)

type Router struct {
	fm                     *app.FlowManager
	apps                   flow.ApplicationHandlers
	userInfoHandlersFabric *IMUserInfoHandlerFactory
}

type Dialog model.IMDialog

func Init(fm *app.FlowManager, fr flow.Router) {
	router := &Router{
		fm: fm,
	}

	router.apps = flow.UnionApplicationMap(
		fr.Handlers(),
		ApplicationsHandlers(router),
	)

	router.userInfoHandlersFabric = NewIMUserInfoHandlerFactory(&IMUserInfoDeviceHandler{}, &IMUserInfoGateHandler{})

	fm.IMRouter = router
}

func (r *Router) GlobalVariable(conn model.Connection, name string) string {
	return r.fm.SchemaVariable(context.TODO(), conn, name)
}

func (r *Router) Handle(conn model.Connection) *model.AppError {
	go r.handle(conn)
	return nil
}

func (r *Router) AddApplications(apps flow.ApplicationHandlers) flow.Handler {
	r2 := *r
	r2.apps = maps.Clone(r.apps)

	maps.Copy(r2.apps, apps)

	return &r2
}

func (r *Router) Request(ctx context.Context, scope *flow.Flow, req model.ApplicationRequest) <-chan model.Result {
	if h, ok := r.apps[req.Id()]; ok {
		if h.ArgsParser != nil {
			return h.Handler(ctx, scope, h.ArgsParser(scope.Connection, req.Args()))
		}

		return h.Handler(ctx, scope, req.Args())
	}

	return flow.Do(func(result *model.Result) {
		result.Err = model.NewAppError("Chat.Request", "chat.request.not_found", nil, fmt.Sprintf("appId=%v not found", req.Id()), http.StatusNotFound)
	})
}

func (r *Router) handle(conn model.Connection) {
	conv := conn.(Dialog)
	err := r.runSchema(conn, conv, conv.SchemaId(), conv.RunContext())

	conv.Stop(err)
}

func beginConversation(ctx context.Context, conversationCh chan<- string, errCh chan<- *model.AppError, conv Dialog) {
	conversation, err := conv.BeginConversation(
		ctx,
		conv.ThreadId(),
		conv.CompleteId(),
		conv.StartMessageID(),
		int32(conv.DomainId()),
	)

	if err != nil {
		select {
		case errCh <- err:
		case <-ctx.Done():
		}

		return
	}

	select {
	case conversationCh <- conversation:
	case <-ctx.Done():
	}
}

func updateConversationID(ctx context.Context, conv Dialog) {
	go func(ctx context.Context, conv Dialog) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second*5)
		defer cancel()

		if err := conv.UpdateConversationID(ctx); err != nil {
			conv.Log().Error("updating conversation id in db after im-thread sync", wlog.Err(err))
		}
	}(ctx, conv)
}

func (r *Router) runSchema(conn model.Connection, conv Dialog, shId int, ctx context.Context) *model.AppError {
	var (
		routing           *model.Routing
		err               *model.AppError
		conversationErrCh = make(chan *model.AppError)
		conversationCh    = make(chan string)
	)

	timeoutCtx, cancel := context.WithTimeout(ctx, time.Second*5)
	defer cancel()

	go beginConversation(timeoutCtx, conversationCh, conversationErrCh, conv)

	if shId > 0 {
		routing, err = r.fm.GetChatRouteFromSchemaId(conv.DomainId(), int32(shId))
	}

	if routing == nil {
		err = model.NewAppError("IM", "im.routing.not_found", nil, "Not found routing schema", http.StatusBadRequest)
	}

	if err != nil {
		if id := conv.CompleteId(); id != "" {
			conv.Complete(id, true)
		}

		return err
	}

	i := flow.New(r, flow.Config{
		SchemaId: routing.SchemaId,
		Name:     routing.Schema.Name,
		Schema:   routing.Schema.Schema,
		Handler:  r,
		Conn:     conv,
		Timezone: routing.TimezoneName,
	})

	_, _ = conn.Set(ctx, map[string]any{
		model.FlowSchemaNameVariable: routing.Schema.Name,
		model.IMVariableThreadID:     conv.ThreadId(),
	})

	select {
	case <-timeoutCtx.Done():
		conv.Log().Error("waiting for begin conversation result", wlog.Err(timeoutCtx.Err()), wlog.String("thread_id", conv.ThreadId()))
	case conversation := <-conversationCh:
		conv.SetConversationID(conversation)
		conn.Set(ctx, model.Variables{
			model.IMVariableConversationID: conversation,
		})

		updateConversationID(ctx, conv)
	case err := <-conversationErrCh:
		conv.Log().Error("beginning conversation", wlog.Err(err), wlog.String("thread_id", conv.ThreadId()))
	}

	flow.Route(ctx, i, r)

	// Park-loop гейтиться на СТАНІ КОНЕКШНА (IsSuspended), НЕ на i.IsCancel().
	// flow.Route виставляє i.cancel=true у трьох випадках, і лише один — це suspend:
	//   1) runCtx скасований Suspend() (handler.go)          → park (чекаємо resume)
	//   2) нода `break` у схемі (break.go)                    → природний кінець
	//   3) інші апи через req.IsCancel() (execute/ai_bridge)  → природний кінець
	// Suspend() ставить state=suspended ДО скасування runCtx, тож для suspend тут
	// IsSuspended()==true, а для break/природного кінця == false — і loop пропускається.
	for conv.IsSuspended() {
		if conv.IsTerminating() {
			return nil // client_leave / stop під час прогону
		}

		select {
		case <-conv.ResumeChan():
			i.ClearCancel()
			i.RepeatInterrupted("recvMessage", "interactiveMenu")
			flow.Route(conv.RunContext(), i, r) // продовжуємо з ноди після joinQueue
		case <-conn.Context().Done():
			return nil // lifetime ctx = термінал
		}
	}

	if !finishNaturally(conv) {
		return nil
	}

	if d, err := i.TriggerScope(flow.TriggerDisconnected); err == nil {
		ctxDisc, cancel := context.WithDeadline(context.Background(), time.Now().Add(10*time.Second))
		flow.Route(ctxDisc, d, r)
		<-ctxDisc.Done()
		cancel()
	}

	return nil
}

// finishNaturally handles the natural end of a schema run. It returns false, doing nothing,
// when the dialog was terminated meanwhile.
func finishNaturally(conv Dialog) bool {
	// Guard проти гонки: Break/Stop (client_leave) міг виставити terminating саме
	// коли перевірялася умова циклу (IsSuspended()==false, але не природний кінець).
	// Без цього ми б помилково виконали Complete/ResumeParent на leave і воскресили
	// джерельну схему.
	if conv.IsTerminating() {
		return false
	}

	conv.MarkCompleted()

	// Природний кінець схеми → pop зі стека контролю. Для owner-бота
	// thread-service робить CompleteBotControl no-op.
	if id := conv.CompleteId(); id != "" {
		conv.Complete(id, false)
	}

	// Локально повертаємо контроль на призупинену джерельну схему (якщо ця була
	// пушнута над нею). Ідемпотентно з майбутнім grant від thread-service.
	conv.ResumeParent()

	return true
}

func (r *Router) Decode(scope *flow.Flow, in, out any) *model.AppError {
	return scope.Decode(in, out)
}

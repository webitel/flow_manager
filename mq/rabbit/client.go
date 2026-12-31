package rabbit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/webitel/wlog"

	"github.com/webitel/flow_manager/model"
	"github.com/webitel/flow_manager/mq"
)

const CallChanBufferCount = 100

var errChannelClosed = errors.New("amqp channel is closed")

const (
	MAX_ATTEMPTS_CONNECT = 100
	RECONNECT_SEC        = 5
)

const (
	EXIT_DECLARE_QUEUE = 111
	EXIT_BIND          = 112
)

type JsonRPCCallStats struct {
	Jsonrpc string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  struct {
		Stats string `json:"stats"`
	} `json:"params"`
}

type AMQP struct {
	settings           *model.MQSettings
	connection         *amqp.Connection
	channel            *amqp.Channel
	callName           string
	execName           string
	nodeName           string
	connectionAttempts int
	stopping           bool
	callEvent          chan model.CallActionData
	execEvent          chan model.ChannelExec
	imEvents           chan any
	ccEvents           chan model.CCQueueEvent
	sysSettingsEvents  chan model.SystemSettingEvent
	queueEvent         mq.QueueEvent
	sync.RWMutex
}

func NewRabbitMQ(settings model.MQSettings, nodeName string) mq.LayeredMQLayer {
	mq_ := &AMQP{
		settings:  &settings,
		callEvent: make(chan model.CallActionData, CallChanBufferCount),
		execEvent: make(chan model.ChannelExec, CallChanBufferCount),
		imEvents:  make(chan any, CallChanBufferCount),
		ccEvents:  make(chan model.CCQueueEvent, CallChanBufferCount),
		nodeName:  nodeName,

		sysSettingsEvents: make(chan model.SystemSettingEvent, CallChanBufferCount),
	}
	mq_.queueEvent = NewQueueMQ(mq_)
	mq_.initConnection()

	return mq_
}

func (a *AMQP) QueueEvent() mq.QueueEvent {
	return a.queueEvent
}

func (a *AMQP) initConnection() {
	var err error

	if a.connectionAttempts >= MAX_ATTEMPTS_CONNECT {
		wlog.Critical("Failed to open AMQP connection...")
		time.Sleep(time.Second)
		os.Exit(1)
	}
	a.connectionAttempts++
	a.connection, err = amqp.Dial(a.settings.Url)
	if err != nil {
		wlog.Critical(fmt.Sprintf("Failed to open AMQP connection to err:%v", err.Error()))
		time.Sleep(time.Second * RECONNECT_SEC)
		a.initConnection()
	} else {
		a.connectionAttempts = 0
		a.Lock()
		a.channel, err = a.connection.Channel()
		a.Unlock()
		if err != nil {
			wlog.Critical(fmt.Sprintf("Failed to open AMQP channel to err:%v", err.Error()))
			time.Sleep(time.Second)
			os.Exit(1)
		} else {
			a.initExchange()
			a.initQueues()
		}
	}
}

func (a *AMQP) initExchange() {
	if err := a.channel.ExchangeDeclare(
		model.FlowExchange,
		"direct",
		true,
		false,
		false,
		false,
		nil,
	); err != nil {
		wlog.Critical(fmt.Sprintf("Failed to create AMQP exchange %s to err:%v", model.FlowExchange, err.Error()))
		time.Sleep(time.Second)
		os.Exit(1)
	}

	if err := a.channel.ExchangeDeclare(
		model.CallCenterExchange,
		"topic",
		true,
		false,
		false,
		false,
		nil,
	); err != nil {
		wlog.Critical(fmt.Sprintf("Failed to create AMQP exchange %s to err:%v", model.CallCenterExchange, err.Error()))
		time.Sleep(time.Second)
		os.Exit(1)
	}

	if err := a.channel.ExchangeDeclare(
		model.EventExchange,
		"topic",
		true,
		false,
		false,
		false,
		nil,
	); err != nil {
		wlog.Critical(fmt.Sprintf("Failed to create AMQP exchange %s to err:%v", model.EventExchange, err.Error()))
		time.Sleep(time.Second)
		os.Exit(1)
	}
}

func (a *AMQP) initQueues() {
	var err error
	var callQueue amqp.Queue
	var execQueue amqp.Queue

	callQueue, err = a.channel.QueueDeclare(model.CallEventQueueName, true, false, false,
		false, amqp.Table{
			"x-queue-type": "quorum",
		})
	if err != nil {
		wlog.Critical(fmt.Sprintf("Failed to declare AMQP queue %v to err:%v", model.CallEventQueueName, err.Error()))
		time.Sleep(time.Second)
		os.Exit(EXIT_DECLARE_QUEUE)
	}

	execQueue, err = a.channel.QueueDeclare(model.FlowExecQueueName, true, false, false,
		false, amqp.Table{
			"x-queue-type": "quorum",
		})
	if err != nil {
		wlog.Critical(fmt.Sprintf("Failed to declare AMQP queue %v to err:%v", model.FlowExecQueueName, err.Error()))
		time.Sleep(time.Second)
		os.Exit(EXIT_DECLARE_QUEUE)
	}

	a.callName = callQueue.Name
	a.execName = execQueue.Name

	wlog.Debug(fmt.Sprintf("Success declare queue %v, %v connected consumers %v", callQueue.Name,
		execQueue.Name, callQueue.Consumers))

	a.subscribeCall()
	a.subscribeExec()
	a.subscribeCC()
	a.subscribeSystemSettings()

	if a.settings.UseIM {
		go a.subscribeIM()
	}
}

func (a *AMQP) subscribeCall() {
	err := a.channel.QueueBind(a.callName, "events.#", model.CallExchange, true, nil)
	if err != nil {
		wlog.Critical(fmt.Sprintf("Error binding queue %s to %s: %s", a.callName, model.CallExchange, err.Error()))
		time.Sleep(time.Second)
		os.Exit(EXIT_BIND)
	}

	err = a.channel.QueueBind(a.callName, "sip.stats", model.OpensipsExchange, true, nil)
	if err != nil {
		wlog.Critical(fmt.Sprintf("Error binding queue %s to %s: %s", a.callName, model.OpensipsExchange, err.Error()))
		time.Sleep(time.Second)
		os.Exit(EXIT_BIND)
	}

	msgs, err := a.channel.Consume(
		a.callName,
		a.nodeName,
		false,
		false,
		false,
		false,
		nil,
	)
	if err != nil {
		wlog.Critical(fmt.Sprintf("Error create consume for queue %s: %s", a.callName, err.Error()))
		time.Sleep(time.Second)
		os.Exit(EXIT_BIND)
	}

	go func() {
		for m := range msgs {
			wlog.Debug(fmt.Sprintf("received a message: %s", m.RoutingKey))

			switch m.Exchange {
			case model.CallExchange:
				a.handleCallMessage(m.Body)
			case model.OpensipsExchange:
				a.handleCallMediaStats(m.Body)
			default:
				wlog.Warn(fmt.Sprintf("unable to parse event, not found exchange %s", m.Exchange))
			}
			m.Ack(false)
		}

		if !a.stopping {
			a.initConnection()
		}
	}()
}

func (a *AMQP) subscribeExec() {
	err := a.channel.QueueBind(a.execName, "exec", model.FlowExchange, true, nil)
	if err != nil {
		wlog.Critical(fmt.Sprintf("Error binding queue %s to %s: %s", a.execName, model.FlowExchange, err.Error()))
		time.Sleep(time.Second)
		os.Exit(EXIT_BIND)
	}

	msgs, err := a.channel.Consume(
		a.execName,
		"",
		false,
		false,
		false,
		false,
		nil,
	)
	if err != nil {
		wlog.Critical(fmt.Sprintf("Error create consume for queue %s: %s", a.execName, err.Error()))
		time.Sleep(time.Second)
		os.Exit(EXIT_BIND)
	}

	go func() {
		for m := range msgs {
			// if m.ContentType != "text/json" {
			// 	wlog.Warn(fmt.Sprintf("Failed receive event content type: %v\n%s", m.ContentType, m.Body))
			// 	continue
			// }

			switch m.Exchange {
			case model.FlowExchange:
				var data model.ChannelExec
				if err := json.Unmarshal(m.Body, &data); err != nil {
					wlog.Warn(fmt.Sprintf("Failed parse event content type: %v\n%s", m.ContentType, string(m.Body)))
				} else {
					a.execEvent <- data
				}
			default:
				wlog.Warn(fmt.Sprintf("unable to parse event, not found exchange %s", m.Exchange))
			}
			m.Ack(false)
		}

		if !a.stopping {
			a.initConnection()
		}
	}()
}

func (a *AMQP) subscribeCC() {
	queueName := fmt.Sprintf("%s.%s", model.CallCenterPrefix, model.NewId()[0:8])

	queue, err := a.channel.QueueDeclare(
		queueName,
		true,
		false,
		false,
		true,
		amqp.Table{
			"x-queue-type": "quorum",
			"x-expires":    10000, // delete after 10s
		},
	)
	if err != nil {
		wlog.Critical(fmt.Sprintf("Failed to declare AMQP queue %v to err:%v", queueName, err.Error()))
		time.Sleep(time.Second)
		os.Exit(EXIT_DECLARE_QUEUE)
	} else {
		wlog.Debug(fmt.Sprintf("Success declare queue %v connected consumers %v", queue.Name, queue.Consumers))
	}

	if err = a.channel.QueueBind(queue.Name, "queue", model.CallCenterExchange, true, nil); err != nil {
		wlog.Critical(fmt.Sprintf("Error binding queue %s to %s: %s", queue.Name, model.CallCenterExchange, err.Error()))
		time.Sleep(time.Second)
		os.Exit(EXIT_BIND)
	}

	msgs, err := a.channel.Consume(
		queue.Name,
		"",
		false,
		false,
		false,
		false,
		nil,
	)
	if err != nil {
		wlog.Critical(fmt.Sprintf("Error create consume for queue %s: %s", queue.Name, err.Error()))
		time.Sleep(time.Second)
		os.Exit(EXIT_BIND)
	}

	go func() {
		for m := range msgs {

			switch m.Exchange {
			case model.CallCenterExchange:
				var ev model.CCQueueEvent
				err = json.Unmarshal(m.Body, &ev)
				if err != nil {
					wlog.Warn(fmt.Sprintf("unable to parse event, %s", err.Error()))
				} else {
					a.ccEvents <- ev
				}

			default:
				wlog.Warn(fmt.Sprintf("unable to parse event, not found exchange %s", m.Exchange))
			}

			m.Ack(false)
		}

		if !a.stopping {
			a.initConnection()
		}
	}()
}

func (a *AMQP) subscribeSystemSettings() {
	queueName := fmt.Sprintf("%s.%s", model.SysSettingsPrefix, model.NewId()[0:8])

	queue, err := a.channel.QueueDeclare(
		queueName,
		false,
		true,
		true,
		false,
		nil,
	)
	if err != nil {
		wlog.Critical(fmt.Sprintf("Failed to declare AMQP queue %v to err:%v", queueName, err.Error()))
		time.Sleep(time.Second)
		os.Exit(EXIT_DECLARE_QUEUE)
	}

	if err = a.channel.QueueBind(queue.Name, model.SystemSettingsObjectName+".#", model.EventExchange, false, nil); err != nil {
		wlog.Critical(fmt.Sprintf("Error binding queue %s to %s: %s", queue.Name, model.EventExchange, err.Error()))
		time.Sleep(time.Second)
		os.Exit(EXIT_BIND)
	}

	msgs, err := a.channel.Consume(
		queue.Name,
		"",
		false,
		false,
		false,
		false,
		nil,
	)
	if err != nil {
		wlog.Critical(fmt.Sprintf("Error create consume for queue %s: %s", queue.Name, err.Error()))
		time.Sleep(time.Second)
		os.Exit(EXIT_BIND)
	}

	go func() {
		for m := range msgs {
			ev, appErr := model.NewSystemSettingEventFromRoutingKey(m.RoutingKey)
			if appErr != nil {
				wlog.Warn(fmt.Sprintf("unable to parse system settings event, %s", appErr.Error()))
			} else {
				a.sysSettingsEvents <- *ev
			}

			m.Ack(false)
		}
	}()
}

func (a *AMQP) handleCallMediaStats(data []byte) {
	var jsonrpc JsonRPCCallStats
	err := json.Unmarshal(data, &jsonrpc)
	if err != nil {
		wlog.Error(fmt.Sprintf("Failed to parse call stats message %s: %s", string(data), err.Error()))
		return
	}
	var callStats model.CallActionMediaStats
	err = json.Unmarshal([]byte(jsonrpc.Params.Stats), &callStats)
	if err != nil {
		wlog.Error(fmt.Sprintf("Failed to parse call stats message %s: %s", string(data), err.Error()))
		return
	}

	userId := 0

	if callStats.UserId != nil {
		userId = int(*callStats.UserId)
	}

	callStats.Id = callStats.CallMediaStats.SipId
	callStats.AppId = model.OpensipsExchange
	callStats.Event = model.CallActionStatsName
	callStats.Timestamp = model.GetMillis()
	if rtt := callStats.RTP.RoundTrip; rtt.Average != nil && *rtt.Average > 0 {
		divide(1000, rtt.Average, rtt.Max, rtt.Min)
	}

	if mos := callStats.RTP.Mos; mos.Average != nil && *mos.Average > 0 {
		divide(10, mos.Average, mos.Min, mos.Max)
	}

	//
	ca := model.CallActionDataWithUser{
		CallActionData: model.CallActionData{
			CallAction: callStats.CallAction,
		},
	}

	if userId != 0 {
		ca.UserId = strconv.Itoa(userId)
	}

	bodyStats, err := json.Marshal(callStats.CallMediaStats)
	if err != nil {
		wlog.Error(fmt.Sprintf("Failed to parse call stats message %s: %s", string(data), err.Error()))
		return
	}
	strStats := string(bodyStats)
	ca.Data = &strStats

	body, err := json.Marshal(ca)
	if err != nil {
		wlog.Error(fmt.Sprintf("Failed to parse call stats message %s: %s", string(data), err.Error()))
		return
	}

	err = a.channel.Publish(model.CallExchange,
		fmt.Sprintf("events.stats..%d.%d", callStats.DomainId, userId),
		false,
		false,
		amqp.Publishing{
			Body:        body,
			ContentType: "text/json",
		},
	)
	if err != nil {
		wlog.Error(fmt.Sprintf("Failed to send call stats message %s: %s", string(data), err.Error()))
		return
	}
}

func divide(by float32, values ...*float32) {
	for _, v := range values {
		if v != nil {
			*v /= by
		}
	}
}

func (a *AMQP) handleCallMessage(data []byte) {
	callAction := model.CallActionData{}
	if err := json.Unmarshal(data, &callAction); err != nil {
		wlog.Error(fmt.Sprintf("parse error: %s", err.Error()))
		return
	}
	wlog.Debug(fmt.Sprintf("call %s [%s] ", callAction.Id, callAction.Event))
	a.callEvent <- callAction
}

func (a *AMQP) Close() {
	wlog.Debug("AMQP receive stop client")
	a.stopping = true
	if a.channel != nil {
		a.channel.Close()
		wlog.Debug("Close AMQP channel")
	}

	if a.connection != nil {
		a.connection.Close()
		wlog.Debug("Close AMQP connection")
	}
}

func (a *AMQP) getChannel() *amqp.Channel {
	a.RLock()
	defer a.RUnlock()

	return a.channel
}

func (a *AMQP) Ping(context.Context) error {
	ch := a.getChannel()
	if ch == nil || ch.IsClosed() {
		return errChannelClosed
	}

	return nil
}

func (a *AMQP) SendJSON(exchange, key string, data []byte) *model.AppError {
	channel := a.getChannel()
	if channel == nil {
		return model.NewAppError("MQ", "mq.publish.channel.err", nil, "Not found publish channel", http.StatusInternalServerError)
	}
	err := channel.Publish(exchange, key, false, false, amqp.Publishing{
		ContentType: "text/json",
		Body:        data,
	})
	if err != nil {
		return model.NewAppError("MQ", "mq.publish.err", nil, err.Error(), http.StatusInternalServerError)
	}

	return nil
}

func (a *AMQP) ConsumeCallEvent() <-chan model.CallActionData {
	return a.callEvent
}

func (a *AMQP) ConsumeExec() <-chan model.ChannelExec {
	return a.execEvent
}

func (a *AMQP) ConsumeIM() <-chan any {
	return a.imEvents
}

func (a *AMQP) ConsumeCCEvents() <-chan model.CCQueueEvent {
	return a.ccEvents
}

func (a *AMQP) ConsumeSystemSettingsEvents() <-chan model.SystemSettingEvent {
	return a.sysSettingsEvents
}

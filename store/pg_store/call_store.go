package sqlstore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lib/pq"

	"github.com/webitel/flow_manager/model"
	"github.com/webitel/flow_manager/store"
)

type SqlCallStore struct {
	SqlStore
}

func NewSqlCallStore(sqlStore SqlStore) store.CallStore {
	st := &SqlCallStore{sqlStore}
	return st
}

func (s SqlCallStore) Save(call *model.CallActionRinging) *model.AppError {
	_, err := s.GetMaster().Exec(`insert into call_center.cc_calls (id, direction, destination, parent_id, "timestamp", state, app_id, from_type, from_name,
                      from_number, from_id, to_type, to_name, to_number, to_id, payload, domain_id, created_at, gateway_id, user_id, queue_id, agent_id, team_id,
					  attempt_id, member_id, grantee_id, params, heartbeat, destination_name, contact_id)
values (:Id, :Direction, :Destination, :ParentId, to_timestamp(:Timestamp::double precision /1000), :State, :AppId, :FromType, :FromName, :FromNumber, :FromId,
        :ToType, :ToName, :ToNumber, :ToId, :Payload, :DomainId, to_timestamp(:CreatedAt::double precision /1000), :GatewayId, :UserId, :QueueId, :AgentId, :TeamId,
		:AttemptId, :MemberId, :GranteeId, :Params::jsonb, case when :Hb::int > 0 then now() end, :DestinationName, :ContactId)
on conflict (id)
    do update set
		created_at = EXCLUDED.created_at,
		direction = EXCLUDED.direction,
		destination = EXCLUDED.destination,
		parent_id = EXCLUDED.parent_id,
		from_type = EXCLUDED.from_type,
		from_name = EXCLUDED.from_name,
		from_number = EXCLUDED.from_number,
		from_id = EXCLUDED.from_id,
		to_type = EXCLUDED.to_type,
		to_name = EXCLUDED.to_name,
		to_number = EXCLUDED.to_number,
		to_id = EXCLUDED.to_id,
		gateway_id = EXCLUDED.gateway_id,
		user_id = EXCLUDED.user_id,
		payload = EXCLUDED.payload,
		queue_id = EXCLUDED.queue_id,
		agent_id = EXCLUDED.agent_id,
		team_id = EXCLUDED.team_id,
		attempt_id = EXCLUDED.attempt_id,
		member_id = EXCLUDED.member_id,
		grantee_Id = EXCLUDED.grantee_Id,
		-- contact_candidates and contact_duplicate are written by contact
		-- identification, not by the call event; keep them when a later event
		-- rewrites params. Calls without them keep the event's params as before.
		params = case when call_center.cc_calls.params -> 'contact_candidates' is not null
				or call_center.cc_calls.params -> 'contact_duplicate' is not null
			then coalesce(EXCLUDED.params, '{}'::jsonb) || jsonb_strip_nulls(jsonb_build_object(
				'contact_candidates', call_center.cc_calls.params -> 'contact_candidates',
				'contact_duplicate', call_center.cc_calls.params -> 'contact_duplicate'))
			else EXCLUDED.params end,
        heartbeat = EXCLUDED.heartbeat,
		state = case when call_center.cc_calls.state = 'idle' then EXCLUDED.state else call_center.cc_calls.state end,
		"timestamp" = coalesce(call_center.cc_calls."timestamp", EXCLUDED."timestamp"),
        destination_name = EXCLUDED.destination_name,
        contact_id = EXCLUDED.contact_id
		`, map[string]any{
		"DomainId":    call.DomainId,
		"Id":          call.Id,
		"Direction":   call.Direction,
		"Destination": call.Destination,
		"ParentId":    call.ParentId,
		"Timestamp":   call.Timestamp,
		"State":       call.Event,
		"AppId":       call.AppId,
		"CreatedAt":   call.Timestamp,
		"FromType":    call.GetFrom().GetType(),
		"FromName":    call.GetFrom().GetName(),
		"FromNumber":  call.GetFrom().GetNumber(),
		"FromId":      call.GetFrom().GetId(),

		"ToType":          call.GetTo().GetType(),
		"ToName":          call.GetTo().GetName(),
		"ToNumber":        call.GetTo().GetNumber(),
		"ToId":            call.GetTo().GetId(),
		"GatewayId":       call.GatewayId,
		"UserId":          call.UserId,
		"QueueId":         call.GetQueueId(),
		"AgentId":         call.GetAgentId(),
		"TeamId":          call.GetTeamId(),
		"AttemptId":       call.GetAttemptId(),
		"MemberId":        call.GetMemberIdId(),
		"GranteeId":       call.GranteeId,
		"Payload":         nil,
		"Params":          call.GetParams(),
		"Hb":              call.Heartbeat,
		"DestinationName": call.DestinationName,
		"ContactId":       call.ContactId,
	})
	if err != nil {
		return model.NewAppError("SqlCallStore.Save", "store.sql_call.save.error", nil,
			fmt.Sprintf("Id=%v %v", call.Id, err.Error()), extractCodeFromErr(err))
	}

	return nil
}

// TODO race... fix remove
func (s SqlCallStore) SetState(call *model.CallAction) *model.AppError {
	_, err := s.GetMaster().Exec(`insert into call_center.cc_calls(id, state, timestamp, app_id, domain_id, created_at)
values (:Id::uuid, :State, to_timestamp(:Timestamp::double precision /1000), :AppId, :DomainId,
	to_timestamp(:Timestamp::double precision /1000))
on conflict (id) where timestamp < to_timestamp(:Timestamp::double precision /1000) and cause isnull
    do update set
      state = EXCLUDED.state,
      timestamp = EXCLUDED.timestamp,
      created_at = coalesce(call_center.cc_calls.created_at, EXCLUDED.created_at)`, map[string]any{
		"Id":        call.Id,
		"State":     call.Event,
		"Timestamp": call.Timestamp,
		"AppId":     call.AppId,
		"DomainId":  call.DomainId,
	})
	if err != nil {
		return model.NewAppError("SqlCallStore.SetState", "store.sql_call.set_state.error", nil,
			fmt.Sprintf("Id=%v, State=%v %v", call.Id, call.Event, err.Error()), extractCodeFromErr(err))
	}

	return nil
}

func (s SqlCallStore) SetHangup(call *model.CallActionHangup) *model.AppError {
	_, err := s.GetMaster().Exec(`insert into call_center.cc_calls (id, state, timestamp, app_id, domain_id, cause,
			sip_code, payload, hangup_by, tags, amd_result, params, talk_sec, amd_ai_result, amd_ai_logs, amd_ai_positive,
		    schema_ids, hangup_phrase, transfer_from, created_at)
values (:Id, :State, to_timestamp(:Timestamp::double precision /1000), :AppId, :DomainId, :Cause,
	:SipCode, :Variables::json, :HangupBy, :Tags, :AmdResult, :Params::jsonb, coalesce(:TalkSec::int, 0), :AmdAiResult,
	:AmdAiResultLog, :AmdAiPositive, :SchemaIds::int[], :HangupPhrase::varchar, :TransferFrom::uuid,
	to_timestamp(:Timestamp::double precision /1000))
on conflict (id) where timestamp <= to_timestamp(:Timestamp::double precision / 1000)
    do update set
      state = EXCLUDED.state,
      cause = EXCLUDED.cause,
      sip_code = EXCLUDED.sip_code,
      payload = coalesce(call_center.cc_calls.payload, '{}') || EXCLUDED.payload,
      hangup_by = EXCLUDED.hangup_by,
	  tags = EXCLUDED.tags,
	  amd_result = EXCLUDED.amd_result,
	  params = coalesce(call_center.cc_calls.params, '{}') || EXCLUDED.params,
	  talk_sec = EXCLUDED.talk_sec::int,
      timestamp = EXCLUDED.timestamp,
      amd_ai_result = EXCLUDED.amd_ai_result,
      amd_ai_logs = EXCLUDED.amd_ai_logs,
      amd_ai_positive = EXCLUDED.amd_ai_positive,
      schema_ids = EXCLUDED.schema_ids,
      hangup_phrase = EXCLUDED.hangup_phrase,
      transfer_from = coalesce(call_center.cc_calls.transfer_from, EXCLUDED.transfer_from),
      created_at = coalesce(call_center.cc_calls.created_at, EXCLUDED.created_at)
     `, map[string]any{
		"Id":             call.Id,
		"State":          call.Event,
		"Timestamp":      call.Timestamp,
		"AppId":          call.AppId,
		"DomainId":       call.DomainId,
		"Cause":          call.Cause,
		"SipCode":        call.SipCode,
		"HangupBy":       call.HangupBy,
		"AmdResult":      call.AmdResult,
		"TalkSec":        call.TalkSec,
		"Tags":           pq.Array(call.Tags),
		"Variables":      call.VariablesToJson(),
		"Params":         call.Parameters(),
		"AmdAiResult":    call.AmdAiResult,
		"AmdAiResultLog": pq.Array(call.AmdAiResultLog),
		"AmdAiPositive":  call.AmdAiPositive,
		"SchemaIds":      pq.Array(call.SchemaIds),
		"HangupPhrase":   call.HangupPhrase,
		"TransferFrom":   call.TransferFrom,
	})
	if err != nil {
		return model.NewAppError("SqlCallStore.SetHangup", "store.sql_call.set_state.error", nil,
			fmt.Sprintf("Id=%v, State=%v %v", call.Id, call.Event, err.Error()), extractCodeFromErr(err))
	}

	return nil
}

func (s SqlCallStore) SetBridged(call *model.CallActionBridge) *model.AppError {
	_, err := s.GetMaster().Exec(`call call_center.cc_call_set_bridged(:Id::uuid, :State::varchar, to_timestamp(:Timestamp::double precision /1000), :AppId::varchar,
    :DomainId::int8, :BridgedId::uuid, :ToName::varchar)`, map[string]any{
		"Id":        call.Id,
		"State":     call.Event,
		"Timestamp": call.Timestamp,
		"AppId":     call.AppId,
		"DomainId":  call.DomainId,
		"BridgedId": call.BridgedId,
		"ToName":    call.To.Name,
	})
	if err != nil {
		return model.NewAppError("SqlCallStore.SetBridged", "store.sql_call.set_bridged.error", nil,
			fmt.Sprintf("Id=%v, State=%v %v", call.Id, call.Event, err.Error()), extractCodeFromErr(err))
	}

	return nil
}

func (s SqlCallStore) Delete(id string) *model.AppError {
	_, err := s.GetMaster().Exec(`delete from call_center.cc_calls
where id = :Id;`, map[string]any{
		"Id": id,
	})
	if err != nil {
		return model.NewAppError("SqlCallStore.Delete", "store.sql_call.delete.error", nil,
			fmt.Sprintf("Id=%v, %v", id, err.Error()), extractCodeFromErr(err))
	}

	return nil
}

func (s SqlCallStore) MoveToHistory(ctx context.Context) ([]model.MissedCall, int, *model.AppError) {
	var rows []struct {
		model.MissedCall

		Missed bool `db:"missed"`
	}

	_, err := s.GetMaster().WithContext(ctx).Select(&rows, `with hb as materialized (
	update call_center.cc_calls
	set state = 'hangup',
		sip_code = 604,
		hangup_at = now() - interval '2s',
		hangup_by = 'service',
		cause = 'MEDIA_TIMEOUT'
	where hangup_at is null and cause is null and heartbeat < now() - (((params->>'heartbeat')::int * 3) || ' sec')::interval),
del_calls as materialized (
    select *
    from call_center.cc_calls c
        where c.hangup_at < now() - '1 sec'::interval
            and c.direction is not null
            and not exists(select 1 from call_center.cc_calls cc where cc.id = c.parent_id)
            and not exists(select 1 from call_center.cc_calls cc where cc.parent_id = case when c.parent_id is null then c.id end and cc.hangup_at is null)
            and not exists(select 1 from call_center.cc_member_attempt att where att.id = c.attempt_id )
    order by c.hangup_at asc
    for update skip locked
    limit 1000
),
dd as (
    delete
    from call_center.cc_calls m
    where m.id in (
        select del_calls.id
        from del_calls
    )
),
legs as materialized (
    select c.id as call_id, ch.id as leg_id
    from del_calls c join call_center.cc_calls ch on ch.parent_id = c.id
    union
    select c.id, ch.id
    from del_calls c join call_center.cc_calls ch on ch.id = c.bridged_id
    union
    select c.id, ch.id
    from del_calls c join call_center.cc_calls ch on ch.transfer_to = c.id
    union
    select c.id, ch.id
    from del_calls c join call_center.cc_calls ch on ch.transfer_from = c.id
),
orphans_del as (
    delete
    from call_center.cc_calls o
    where o.direction is null and o.hangup_at < now() - '1 hour'::interval
),
ins as (
    insert
into call_center.cc_calls_history (created_at, id, direction, destination, parent_id, app_id, from_type, from_name,
                                   from_number, from_id,
                                   to_type, to_name, to_number, to_id, payload, domain_id, answered_at, bridged_at,
                                   hangup_at, hold_sec, cause, sip_code, bridged_id,
                                   gateway_id, user_id, queue_id, team_id, agent_id, attempt_id, member_id, hangup_by,
                                   transfer_from, transfer_to, amd_result, amd_duration,
                                   tags, grantee_id, "hold", user_ids, agent_ids, gateway_ids, queue_ids, team_ids, params,
								   blind_transfer, talk_sec, amd_ai_result, amd_ai_logs, amd_ai_positive, contact_id, search_number,
  								   schema_ids, hangup_phrase, blind_transfers, attempt_ids)
select coalesce(c.created_at, least(c.progress_at, c.answered_at, c.bridged_at, c.hangup_at)) created_at,
       c.id::uuid,
       c.direction,
       c.destination,
       c.parent_id::uuid,
       c.app_id,
       c.from_type,
       c.from_name,
       c.from_number,
       c.from_id,
       c.to_type,
       c.to_name,
       c.to_number,
       c.to_id,
       coalesce(p_vars, '{}'),
       c.domain_id,
       c.answered_at,
       c.bridged_at,
       c.hangup_at,
       c.hold_sec,
       c.cause,
       c.sip_code,
       c.bridged_id::uuid,
       c.gateway_id,
       c.user_id,
       c.queue_id,
       c.team_id,
       c.agent_id,
       c.attempt_id,
       c.member_id,
       c.hangup_by,
       c.transfer_from::uuid,
       c.transfer_to::uuid,
       c.amd_result,
       c.amd_duration,
       c.tags,
       c.grantee_id,
       c.hold,
       c.user_ids,
       c.agent_ids,
       c.gateway_ids,
       c.queue_ids,
       c.team_ids,
	   c.params,
	   c.blind_transfer,
	   c.talk_sec,
	   c.amd_ai_result,
	   c.amd_ai_logs,
	   c.amd_ai_positive,
	   c.contact_id,
	   c.search_number,
       c.schema_ids,
	   c.hangup_phrase,
	   c.blind_transfers,
	   c.rattempt_ids
from (
         select (t.r).*,
                case when (t.r).agent_id is null then t.agent_ids else (t.r).agent_id || t.agent_ids end agent_ids,
                case when (t.r).user_id is null then t.user_ids else (t.r).user_id || t.user_ids end     user_ids,
                case
                    when (t.r).gateway_id is null then t.gateway_ids
                    else (t.r).gateway_id || t.gateway_ids end                                          gateway_ids,
                case when (t.r).queue_id is null then t.queue_ids else (t.r).queue_id || t.queue_ids end queue_ids,
                case when (t.r).team_id is null then t.team_ids else (t.r).team_id || t.team_ids end team_ids,
                case when (t.r).attempt_id is null then t.attempt_ids else (t.r).attempt_id || t.attempt_ids end rattempt_ids,
				coalesce(t.p_vars, '{}') || coalesce((t.r).payload, '{}')  as p_vars,
				t.search_number
         from (
                  select c::call_center.cc_calls as                                    r,
                         array_agg(distinct ch.user_id)
                         filter ( where c.parent_id is null and ch.user_id is not null )    user_ids,
                         array_agg(distinct ch.agent_id)
                         filter ( where c.parent_id is null and ch.agent_id is not null )   agent_ids,
                         array_agg(distinct ch.queue_id)
                         filter ( where c.parent_id is null and ch.queue_id is not null )   queue_ids,
                         array_agg(distinct ch.gateway_id)
                         filter ( where c.parent_id is null and ch.gateway_id is not null ) gateway_ids,
                         array_agg(distinct ch.team_id)
                         filter ( where c.parent_id is null and ch.team_id is not null ) team_ids,
                         array_agg(distinct ch.attempt_id)
                         filter ( where c.parent_id is null and ch.attempt_id is not null ) attempt_ids,
						 call_center.jsonb_concat_agg(ch.payload) p_vars,
						 string_agg(distinct nums.from_number, '|') filter ( where  nums.from_number != '' and nums.from_number is not null ) search_number
                  from del_calls c
                           left join legs l on l.call_id = c.id
                           left join call_center.cc_calls ch on ch.id = l.leg_id
						   left join lateral (
										select c.from_number
										union distinct
										select c.to_number
										union distinct
										select c.destination
										union distinct
										select ch.from_number
										union distinct
										select ch.to_number
										union distinct
										select ch.destination
									) nums on true
							  group by 1
						  ) t
     ) c
    on conflict do nothing
    returning  id, parent_id::uuid, bridged_id, user_id, domain_id
)
select i.id,
    coalesce(i.user_id, 0) as user_id,
    i.domain_id,
    i.bridged_id is null and i.parent_id is not null and i.user_id is not null as missed
from ins as i`)
	if err != nil {
		return nil, 0, model.NewAppError(
			"SqlCallStore.MoveToHistory",
			"store.sql_call.move_to_store.error",
			nil,
			err.Error(),
			extractCodeFromErr(err),
		)
	}

	var missedCalls []model.MissedCall

	for _, row := range rows {
		if row.Missed {
			missedCalls = append(missedCalls, row.MissedCall)
		}
	}

	return missedCalls, len(rows), nil
}

func (s SqlCallStore) DeleteIdle(ctx context.Context, maxAgeSec int) (int, *model.AppError) {
	res, err := s.GetMaster().WithContext(ctx).Exec(`
		delete from call_center.cc_calls
		where state = 'idle'
    		and hangup_at is null
      		and coalesce(created_at, "timestamp") < now() - (:MaxAge::int || ' sec')::interval`,
		map[string]any{
			"MaxAge": maxAgeSec,
		},
	)
	if err != nil {
		return 0, model.NewAppError("SqlCallStore.DeleteIdle", "store.sql_call.delete_idle.error", nil, err.Error(), extractCodeFromErr(err))
	}

	count, err := res.RowsAffected()
	if err != nil {
		return 0, model.NewAppError("SqlCallStore.DeleteIdle", "store.sql_call.delete_idle.error", nil, err.Error(), extractCodeFromErr(err))
	}

	return int(count), nil
}

func (s SqlCallStore) UpdateFrom(id string, name, number, destination *string) *model.AppError {
	_, err := s.GetMaster().Exec(`update call_center.cc_calls
set from_number = coalesce(:Number, from_number),
    from_name = coalesce(:Name, from_name),
    destination = coalesce(:Destination, destination)
where id = :Id`, map[string]any{
		"Number":      number,
		"Name":        name,
		"Destination": destination,
		"Id":          id,
	})
	if err != nil {
		return model.NewAppError("SqlCallStore.UpdateFrom", "store.sql_call.update_from.app_error", nil, err.Error(), extractCodeFromErr(err))
	}

	return nil
}

// todo only mod_google
func (s SqlCallStore) SaveTranscript(transcribe *model.CallActionTranscript) *model.AppError {
	r, _ := json.Marshal(transcribe.Transcript)
	_, err := s.GetMaster().Exec(`insert into call_center.cc_calls_transcribe (call_id, confidence, transcribe, response)
select :CallId, (x.j->'alternatives'->0->'confidence')::text::numeric,
        x.j->'alternatives'->0->>'transcript' as transcript,
        x.j
from (
    select :R::jsonb as j
) x;`, map[string]any{
		"CallId": transcribe.Id,
		"R":      r,
	})
	if err != nil {
		return model.NewAppError("SqlCallStore.SaveTranscribe", "store.sql_call.save_transcribe.app_error", nil, err.Error(), extractCodeFromErr(err))
	}

	return nil
}

func (s SqlCallStore) LastBridged(domainId int64, number, hours string, dialer, inbound, outbound *string, queueIds []int, mapRes model.Variables) (model.Variables, *model.AppError) {
	f := make([]string, 0)

	for k, v := range mapRes {
		val := ""
		switch v {
		case "extension":
			val = "extension::varchar as " + pq.QuoteIdentifier(k)
		case "id":
			val = "id::varchar as " + pq.QuoteIdentifier(k)
		case "queue_id":
			val = "queue_id::varchar as " + pq.QuoteIdentifier(k)
		case "agent_id":
			val = "agent_id::varchar as " + pq.QuoteIdentifier(k)
		case "description":
			val = "description::varchar as " + pq.QuoteIdentifier(k)
		case "created_at":
			val = "created_at::varchar as " + pq.QuoteIdentifier(k)
		case "gateway_id":
			val = "gateway_id::varchar as " + pq.QuoteIdentifier(k)
		case "destination":
			val = "destination::varchar as " + pq.QuoteIdentifier(k)
		default:

			if !strings.HasPrefix(fmt.Sprintf("%s", v), "variables.") {
				continue
			}

			val = fmt.Sprintf("coalesce(regexp_replace((h.variables->%s)::text, '\n|\t', ' ', 'g'), '') as %s", pq.QuoteLiteral(fmt.Sprintf("%s", v)[10:]), pq.QuoteIdentifier(k))
		}

		f = append(f, val)
	}

	var t *properties

	// fixme extension dialer logic
	err := s.GetReplica().SelectOne(&t, `select row_to_json(t) variables
from (select `+strings.Join(f, ", ")+`
      from (select to_char(h.created_at, 'YYYY-MM-DD"T"HH24:MI:SS"Z"') created_at,
                   coalesce(case
                                when h.direction = 'inbound' or q.type = any (array [4,5]::smallint[]) then h.to_number
                                else h.from_number end, '') as         extension,
                   h.queue_id,
                   ah.agent_id,
                   coalesce(regexp_replace(ah.description, '\n|\t',  ' ', 'g'), '')             as         description,
                   h.gateway_id,
                   h.payload                                as         variables,
				   h.id,
			       h.destination
            from (select h.created_at,
                         h.direction,
                         h.to_number,
                         h.from_number,
                         h.queue_id,
                         h.gateway_id,
                         h.payload,
                         h.id,
                         h.destination,
                         h.domain_id
                  from call_center.cc_calls_history h
                  where (h.domain_id = :DomainId and h.created_at > now() - (:Hours::varchar || ' hours')::interval)
                    and (:QueueIds::int[] isnull or (h.queue_id = any (:QueueIds) or h.queue_id isnull))
                    and (
                          (h.domain_id = :DomainId and h.destination ~~* :Number::varchar)
                          or (h.domain_id = :DomainId and h.to_number ~~* :Number::varchar)
                          or (h.domain_id = :DomainId and h.from_number ~~* :Number::varchar)
                      )
                    and h.parent_id isnull
                    and (
                          ((:Dialer::varchar isnull or :Dialer::varchar = 'false') and
                           (:Inbound::varchar isnull or :Inbound::varchar = 'false') and
                           (:Outbound::varchar isnull or :Outbound::varchar = 'false')) or
                          (
                                  case
                                      when :Dialer::varchar notnull and :Dialer::varchar != 'false' then
                                              h.attempt_id notnull and case :Dialer
                                                                           when 'bridged' then h.bridged_at notnull
                                                                           when 'attempt' then h.bridged_at isnull
                                                                           else true end
                                      else false end
                                  or case
                                         when :Inbound::varchar notnull and :Inbound::varchar != 'false' then
                                                     h.direction = 'inbound' and case :Inbound
                                                                                     when 'bridged' then h.bridged_at notnull
                                                                                     when 'attempt' then h.bridged_at isnull
                                                                                     else true end
                                         else false end
                                  or case
                                         when :Outbound::varchar notnull and :Outbound::varchar != 'false' then
                                                     h.direction = 'outbound' and case :Outbound
                                                                                      when 'bridged' then h.bridged_at notnull
                                                                                      when 'attempt' then h.bridged_at isnull
                                                                                      else true end
                                         else false end
                              )
                      )
                  order by h.created_at + interval '0' desc
                  limit 1) h
                     left join call_center.cc_queue q on q.id = h.queue_id
                     left join lateral (select ah.agent_id, ah.description
                                        from call_center.cc_member_attempt_history ah
                                        where ah.domain_id = h.domain_id
                                          and ah.member_call_id = h.id::text
                                        limit 1) ah on true) h) t`, map[string]any{
		"DomainId": domainId,
		"Hours":    hours,
		"Number":   number,
		"Dialer":   dialer,
		"Inbound":  inbound,
		"Outbound": outbound,
		"QueueIds": pq.Array(queueIds),
	})
	if err != nil {
		return nil, model.NewAppError("SqlCallStore.LastBridgedExtension", "store.sql_call.get_last_bridged.app_error", nil, err.Error(), extractCodeFromErr(err))
	}

	return t.Variables, nil
}

func (s SqlCallStore) SetGranteeId(domainId int64, id string, granteeId int64) *model.AppError {
	_, err := s.GetMaster().Exec(`update call_center.cc_calls
set grantee_id = :GranteeId
where domain_id = :DomainId and id = :Id;`, map[string]any{
		"DomainId":  domainId,
		"GranteeId": granteeId,
		"Id":        id,
	})
	if err != nil {
		model.NewAppError("SqlCallStore.SetGranteeId", "store.sql_call.set_grantee.app_error", nil, err.Error(), extractCodeFromErr(err))
	}

	return nil
}

func (s SqlCallStore) SetUserId(domainId int64, id string, userId int64) *model.AppError {
	_, err := s.GetMaster().Exec(`update call_center.cc_calls
set user_id = :UserId
where domain_id = :DomainId and id = :Id;`, map[string]any{
		"DomainId": domainId,
		"UserId":   userId,
		"Id":       id,
	})
	if err != nil {
		return model.NewAppError("SqlCallStore.SetUserId", "store.sql_call.set_user_id.app_error", nil, err.Error(), extractCodeFromErr(err))
	}

	return nil
}

func (s SqlCallStore) SetBlindTransfer(domainId int64, id, destination string) *model.AppError {
	_, err := s.GetMaster().Exec(`update call_center.cc_calls
set blind_transfer = :Destination::varchar,
    blind_transfers = coalesce(blind_transfers, '[]')::jsonb || jsonb_build_object('number', :Destination::varchar, 'time', (extract(epoch from now())::numeric * 1000)::int8)
where id = :Id and domain_id = :DomainId`, map[string]any{
		"Id":          id,
		"DomainId":    domainId,
		"Destination": destination,
	})
	if err != nil {
		return model.NewAppError("SqlCallStore.SetBlindTransfer", "store.sql_call.set_blind_transfer.app_error", nil, err.Error(), extractCodeFromErr(err))
	}

	return nil
}

// Outcomes of a conditional write to a call: done (written), kept (the call
// already has the value, left as it is), missing (no row yet) or retry. retry
// means the statement saw a row it could not write: MoveToHistory moved it
// meanwhile and the history row is invisible to this statement's snapshot, or
// a concurrent writer changed it. The statement runs again with a fresh
// snapshot, which tells the cases apart.
const (
	writeDone  = "done"
	writeKept  = "kept"
	writeRetry = "retry"
	// writeAttempts covers one such change between two statements.
	writeAttempts = 2
)

// SetContactIDIfEmpty sets contact_id only where it is still null, so an
// automatic binding never replaces one set meanwhile by an operator or a
// schema. The history row is written only once the call left cc_calls.
//
// found reports whether the call row exists at all: false while the ringing
// event has not inserted it yet, so the caller can retry.
func (s SqlCallStore) SetContactIDIfEmpty(domainID int64, id string, contactID int64) (set, found bool, appErr *model.AppError) {
	var state string

	for range writeAttempts {
		err := s.GetMaster().SelectOne(&state, `with ua as (
    update call_center.cc_calls
        set contact_id = :ContactId
        where id = :Id and domain_id = :DomainId and contact_id is null
        returning id),
     uh as (
    update call_center.cc_calls_history h
        set contact_id = :ContactId
        where h.id = :Id and h.domain_id = :DomainId and h.contact_id is null
            and not exists(select 1 from call_center.cc_calls c where c.id = :Id and c.domain_id = :DomainId)
        returning h.id)
select case
    when exists(select 1 from ua) or exists(select 1 from uh) then 'done'
    when exists(select 1 from call_center.cc_calls c where c.id = :Id and c.domain_id = :DomainId and c.contact_id is not null)
        or exists(select 1 from call_center.cc_calls_history h where h.id = :Id and h.domain_id = :DomainId and h.contact_id is not null) then 'kept'
    when exists(select 1 from call_center.cc_calls c where c.id = :Id and c.domain_id = :DomainId)
        or exists(select 1 from call_center.cc_calls_history h where h.id = :Id and h.domain_id = :DomainId) then 'retry'
    else 'missing' end`, map[string]any{
			"DomainId":  domainID,
			"ContactId": contactID,
			"Id":        id,
		})
		if err != nil {
			return false, false, model.NewAppError("SqlCallStore.SetContactIDIfEmpty", "store.sql_call.set_contact_id_if_empty.app_error", nil, err.Error(), extractCodeFromErr(err))
		}

		if state != writeRetry {
			break
		}
	}

	// A row still unwritable after the retry is left to the caller's retries.
	return state == writeDone, state == writeDone || state == writeKept, nil
}

func (s SqlCallStore) SetContactId(domainId int64, id string, contactId int64) *model.AppError {
	_, err := s.GetMaster().Exec(`with ua as (
    update call_center.cc_calls
        set contact_id = :ContactId
        where id = :Id and domain_id = :DomainId
        returning id),
     uh as (
         update call_center.cc_calls_history h
             set contact_id = :ContactId
             from (select *
                   from (select ua.id
                         from ua
                         union
                         select null) x
                   order by x.id nulls last
                   limit 1) x
             where h.id = :Id and h.domain_id = :DomainId
                 and x.id isnull
             returning h.id)
select ua.id as id
from ua
union all
select uh.id as id
from uh`, map[string]any{
		"DomainId":  domainId,
		"ContactId": contactId,
		"Id":        id,
	})
	if err != nil {
		return model.NewAppError("SqlCallStore.SetContactId", "store.sql_call.set_contact.app_error", nil, err.Error(), extractCodeFromErr(err))
	}

	return nil
}

func (s SqlCallStore) ContactCandidates(domainID int64, id string) ([]byte, *model.AppError) {
	var res *string

	// Master, not a replica: the list is read, merged and written back, and a
	// lagging read would drop the previous run's candidates.
	err := s.GetMaster().SelectOne(&res, `select coalesce(
	(select c.params -> 'contact_candidates' from call_center.cc_calls c where c.id = :Id and c.domain_id = :DomainId),
	(select h.params -> 'contact_candidates' from call_center.cc_calls_history h where h.id = :Id and h.domain_id = :DomainId)
)::text`, map[string]any{
		"DomainId": domainID,
		"Id":       id,
	})
	if err != nil {
		return nil, model.NewAppError("SqlCallStore.ContactCandidates", "store.sql_call.contact_candidates.app_error", nil, err.Error(), extractCodeFromErr(err))
	}

	if res == nil {
		return nil, nil
	}

	return []byte(*res), nil
}

func (s SqlCallStore) SetContactCandidates(domainID int64, id string, candidates, duplicate []byte, onlyIfAbsent bool) (bool, *model.AppError) {
	// duplicate is null when the call has no duplicate record: jsonb_strip_nulls
	// then keeps a stored one. onlyIfAbsent writes only over an empty list, so a
	// late retry never replaces what a later run stored.
	var dup *string

	if len(duplicate) > 0 {
		v := string(duplicate)
		dup = &v
	}

	var state string

	for range writeAttempts {
		err := s.GetMaster().SelectOne(&state, `with ua as (
    update call_center.cc_calls
        set params = coalesce(params, '{}'::jsonb) || jsonb_strip_nulls(jsonb_build_object(
            'contact_candidates', :Candidates::jsonb, 'contact_duplicate', :Duplicate::jsonb))
        where id = :Id and domain_id = :DomainId
            and (not :OnlyIfAbsent::bool or params -> 'contact_candidates' is null)
        returning id),
     uh as (
    update call_center.cc_calls_history h
        set params = coalesce(h.params, '{}'::jsonb) || jsonb_strip_nulls(jsonb_build_object(
            'contact_candidates', :Candidates::jsonb, 'contact_duplicate', :Duplicate::jsonb))
        where h.id = :Id and h.domain_id = :DomainId
            and (not :OnlyIfAbsent::bool or h.params -> 'contact_candidates' is null)
            and not exists(select 1 from ua)
        returning h.id)
select case
    when exists(select 1 from ua) or exists(select 1 from uh) then 'done'
    when :OnlyIfAbsent::bool and (
        exists(select 1 from call_center.cc_calls c where c.id = :Id and c.domain_id = :DomainId and c.params -> 'contact_candidates' is not null)
        or exists(select 1 from call_center.cc_calls_history h where h.id = :Id and h.domain_id = :DomainId and h.params -> 'contact_candidates' is not null)) then 'kept'
    when exists(select 1 from call_center.cc_calls c where c.id = :Id and c.domain_id = :DomainId)
        or exists(select 1 from call_center.cc_calls_history h where h.id = :Id and h.domain_id = :DomainId) then 'retry'
    else 'missing' end`, map[string]any{
			"DomainId":     domainID,
			"Id":           id,
			"Candidates":   string(candidates),
			"Duplicate":    dup,
			"OnlyIfAbsent": onlyIfAbsent,
		})
		if err != nil {
			return false, model.NewAppError("SqlCallStore.SetContactCandidates", "store.sql_call.set_contact_candidates.app_error", nil, err.Error(), extractCodeFromErr(err))
		}

		if state != writeRetry {
			break
		}
	}

	return state == writeDone || state == writeKept, nil
}

func (s SqlCallStore) SetVariables(id string, vars *model.CallVariables) *model.AppError {
	_, err := s.GetMaster().Exec(`with a as (
    update call_center.cc_calls c
        set payload = coalesce(payload, '{}') || :Vars
    where c.id = :Id::uuid
    returning c.id
), h as (
    update call_center.cc_calls_history c
        set payload = coalesce(payload, '{}') || :Vars
    where c.id = :Id::uuid
    returning c.id
)
select *
from (
    select id
    from a
    union all
    select id
    from h
 ) as t
where t.id notnull
limit 1`, map[string]any{
		"Id":   id,
		"Vars": vars.ToMapJson(),
	})
	if err != nil {
		return model.NewAppError("SqlCallStore.SetVariables", "store.sql_call.set_vars.app_error", nil, err.Error(), extractCodeFromErr(err))
	}

	return nil
}

func (s SqlCallStore) SetHeartbeat(id string) *model.AppError {
	_, err := s.GetMaster().Exec(`update call_center.cc_calls
set heartbeat = now() + (params->>'heartbeat' || ' sec')::interval
where id = :Id`, map[string]any{
		"Id": id,
	})
	if err != nil {
		return model.NewAppError("SqlCallStore.SetHeartbeat", "store.sql_call.heartbeat.error", nil,
			fmt.Sprintf("Id=%v %v", id, err.Error()), extractCodeFromErr(err))
	}

	return nil
}

func (s SqlCallStore) SaveProgress(ctx context.Context, p *model.CallActionProgress) *model.AppError {
	const query = `
		update call_center.cc_calls
		set params = coalesce(params, '{}'::jsonb) || jsonb_strip_nulls(
			jsonb_build_object('ua', :UserAgent::text)
		)
		where id = :ID::uuid;
	`

	args := map[string]any{
		"ID":        p.Id,
		"UserAgent": p.UserAgentOrNil(),
	}

	if _, err := s.GetMaster().WithContext(ctx).Exec(query, args); err != nil {
		return model.NewAppError(
			"SqlCallStore.SaveProgress",
			"store.sql_call.progress.error",
			nil,
			fmt.Sprintf("ID=%s %+v", p.Id, err),
			extractCodeFromErr(err),
		)
	}

	return nil
}

func (s SqlCallStore) SaveMediaStats(stats *model.CallActionMediaStats) *model.AppError {
	_, err := s.GetMaster().Exec(`insert into call_center.cc_calls_media_stats (created_at, sip_id, domain_id, user_id,
  mos_avg, mos_min, mos_min_at, mos_max,
                                                mos_max_at, jitter_avg, jitter_min, jitter_min_at, jitter_max,
  jitter_max_at,
                                                packetloss_avg, packetloss_min, packetloss_min_at, packetloss_max,
  packetloss_max_at,
                                                roundtrip_avg, roundtrip_max, roundtrip_max_at, roundtrip_min,
  roundtrip_min_at)
  values (now(), :SipId, :DomainId, :UserId, :MosAvg, :MosMin, :MosMinAt, :MosMax, :MosMaxAt, :JitterAvg, :JitterMin,
          :JitterMinAt, :JitterMax, :JitterMaxAt, :PacketlossAvg, :PacketlossMin, :PacketlossMinAt, :PacketlossMax,
  :PacketlossMaxAt,
          :RoundtripAvg, :RoundtripMax, :RoundtripMaxAt, :RoundtripMin, :RoundtripMinAt)
  on conflict (sip_id, domain_id) do update set
          created_at        = now(),
          user_id           = excluded.user_id,
          mos_avg           = excluded.mos_avg,
          mos_min           = excluded.mos_min,
          mos_min_at        = excluded.mos_min_at,
          mos_max           = excluded.mos_max,
          mos_max_at        = excluded.mos_max_at,
          jitter_avg        = excluded.jitter_avg,
          jitter_min        = excluded.jitter_min,
          jitter_min_at     = excluded.jitter_min_at,
          jitter_max        = excluded.jitter_max,
          jitter_max_at     = excluded.jitter_max_at,
          packetloss_avg    = excluded.packetloss_avg,
          packetloss_min    = excluded.packetloss_min,
          packetloss_min_at = excluded.packetloss_min_at,
          packetloss_max    = excluded.packetloss_max,
          packetloss_max_at = excluded.packetloss_max_at,
          roundtrip_avg     = excluded.roundtrip_avg,
          roundtrip_max     = excluded.roundtrip_max,
          roundtrip_max_at  = excluded.roundtrip_max_at,
          roundtrip_min     = excluded.roundtrip_min,
          roundtrip_min_at  = excluded.roundtrip_min_at`, map[string]any{
		"DomainId":        stats.DomainId,
		"SipId":           stats.SipId,
		"UserId":          stats.UserId,
		"MosAvg":          stats.RTP.Mos.Average,
		"MosMin":          stats.RTP.Mos.Min,
		"MosMinAt":        stats.RTP.Mos.MinAt,
		"MosMax":          stats.RTP.Mos.Max,
		"MosMaxAt":        stats.RTP.Mos.MaxAt,
		"JitterAvg":       stats.RTP.Jitter.Average,
		"JitterMin":       stats.RTP.Jitter.Min,
		"JitterMinAt":     stats.RTP.Jitter.MinAt,
		"JitterMax":       stats.RTP.Jitter.Max,
		"JitterMaxAt":     stats.RTP.Jitter.MaxAt,
		"PacketlossAvg":   stats.RTP.PacketLoss.Average,
		"PacketlossMin":   stats.RTP.PacketLoss.Min,
		"PacketlossMinAt": stats.RTP.PacketLoss.MinAt,
		"PacketlossMax":   stats.RTP.PacketLoss.Max,
		"PacketlossMaxAt": stats.RTP.PacketLoss.MaxAt,
		"RoundtripAvg":    stats.RTP.RoundTrip.Average,
		"RoundtripMax":    stats.RTP.RoundTrip.Max,
		"RoundtripMaxAt":  stats.RTP.RoundTrip.MaxAt,
		"RoundtripMin":    stats.RTP.RoundTrip.Min,
		"RoundtripMinAt":  stats.RTP.RoundTrip.MinAt,
	})
	if err != nil {
		return model.NewAppError("SqlCallStore.SaveMediaStats", "store.sql_call.media.error",
			nil, err.Error(), extractCodeFromErr(err))
	}

	return nil
}

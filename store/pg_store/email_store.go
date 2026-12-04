package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"golang.org/x/oauth2"

	"github.com/lib/pq"

	"github.com/webitel/flow_manager/model"
	"github.com/webitel/flow_manager/store"
)

type SqlEmailStore struct {
	SqlStore
}

func NewSqlEmailStore(sqlStore SqlStore) store.EmailStore {
	st := &SqlEmailStore{sqlStore}
	return st
}

func (s *SqlEmailStore) LastBridged(ctx context.Context, domainId int64, number, hours string, queueIds []int, mapRes model.Variables) (model.Variables, *model.AppError) {
	result := make(model.Variables, len(mapRes))
	for name, value := range mapRes {
		field, ok := value.(string)
		if !ok || (field != "agent_id" && field != "extension" && field != "queue_id") {
			return nil, model.NewAppError("SqlEmailStore.LastBridged", "store.sql_email.get_last_bridged.invalid_field", nil,
				"Email lastBridged supports agent_id, extension and queue_id in set", http.StatusBadRequest)
		}
		result[name] = ""
	}
	number = model.NormalizeEmailRoutingAddress(number)
	if number == "" || len(mapRes) == 0 {
		return result, nil
	}

	var agentId, extension, queueId string
	// One primary snapshot also sees a completed attempt before SaveToHistory.
	err := s.GetMaster().WithContext(ctx).QueryRow(`with completed as (
    select id, agent_id, queue_id, leaving_at
    from call_center.cc_member_attempt
    where domain_id = $1 and channel = 'email'
        and state = 'leaving' and leaving_at is not null
        and leaving_at > now() - ($3::varchar || ' hours')::interval
        and destination->>'number' = $2
        and ($4::int[] is null or queue_id = any($4::int[]))
        and bridged_at is not null and agent_id is not null
        and result in ('processed', 'processing_timeout')
    union all
    select id, agent_id, queue_id, leaving_at
    from call_center.cc_member_attempt_history
    where domain_id = $1 and channel = 'email'
        and leaving_at is not null
        and leaving_at > now() - ($3::varchar || ' hours')::interval
        and destination->>'number' = $2
        and ($4::int[] is null or queue_id = any($4::int[]))
        and bridged_at is not null and agent_id is not null
        and result in ('processed', 'processing_timeout')
)
select h.agent_id::text, coalesce(u.extension, ''), coalesce(h.queue_id::text, '')
from (
    select id, agent_id, queue_id
    from completed
    order by leaving_at desc, id desc
    limit 1
) h
join call_center.cc_agent a on a.id = h.agent_id and a.domain_id = $1
left join directory.wbt_user u on u.id = a.user_id and u.dc = $1`,
		domainId, number, hours, pq.Array(queueIds)).Scan(&agentId, &extension, &queueId)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return nil, model.NewAppError("SqlEmailStore.LastBridged", "store.sql_email.get_last_bridged.app_error", nil,
			err.Error(), extractCodeFromErr(err))
	}

	fields := map[string]string{"agent_id": agentId, "extension": extension, "queue_id": queueId}
	for name, field := range mapRes {
		result[name] = fields[field.(string)]
	}
	return result, nil
}

func (s *SqlEmailStore) ProfileTaskFetch(node string) ([]*model.EmailProfileTask, *model.AppError) {
	var tasks []*model.EmailProfileTask

	_, err := s.GetMaster().Select(&tasks, `update call_center.cc_email_profile
set last_activity_at = now(),
    state            = 'active'
where id in (select id
             from call_center.cc_email_profile
             where ((enabled and "listen"))
               and last_activity_at < now() - (fetch_interval || ' sec')::interval
             order by last_activity_at nulls first
             limit 100 for update skip locked )
returning id, (extract(EPOCH from updated_at) * 1000)::int8 updated_at`)

	if err != nil {
		return nil, model.NewAppError("SqlEmailStore.ProfileTaskFetch", "store.sql_email.task_profiles.error", nil,
			err.Error(), extractCodeFromErr(err))
	}

	return tasks, nil
}

func (s *SqlEmailStore) Save(domainId int64, m *model.Email) *model.AppError {
	id, err := s.GetMaster().SelectInt(`insert into call_center.cc_email ("from", "to", profile_id, subject, cc, body, direction, message_id, sender, reply_to,
                      in_reply_to, parent_id, html, attachment_ids, contact_ids, owner_id, cid)
values (:From, :To, :ProfileId, :Subject, :Cc, :Body::text, :Direction, :MessageId, :Sender, :ReplyTo, :InReplyTo, (select m.id
                                                                                                       from call_center.cc_email m
                                                                                                       where m.in_reply_to = :MessageId limit 1), 
		:Html::text, :AttachmentIds::int8[], :ContactIds::int8[], :OwnerId::int8, :Cid::jsonb)
	   returning id
`, map[string]interface{}{
		"From":          pq.Array(m.From),
		"To":            pq.Array(m.To),
		"ProfileId":     m.ProfileId,
		"Subject":       m.Subject,
		"Cc":            pq.Array(m.CC),
		"Body":          m.Body,
		"Direction":     m.Direction,
		"MessageId":     m.MessageId,
		"Sender":        pq.Array(m.Sender),
		"ReplyTo":       pq.Array(m.ReplyTo),
		"InReplyTo":     m.InReplyTo,
		"Html":          m.HtmlBody,
		"AttachmentIds": pq.Array(m.AttachmentIds()),
		"ContactIds":    pq.Array(m.ContactIds),
		"OwnerId":       m.OwnerId,
		"Cid":           m.CIDJson(),
	})

	if err != nil {
		return model.NewAppError("SqlEmailStore.Save", "store.sql_email.save.error", nil,
			err.Error(), extractCodeFromErr(err))
	}
	m.Id = id
	return nil
}

func (s *SqlEmailStore) GetProfile(id int) (*model.EmailProfile, *model.AppError) {
	var profile *model.EmailProfile

	err := s.GetReplica().SelectOne(&profile, `select t.id,
       t.name,
       t.login,
       t.password,
       t.mailbox,
       coalesce(t.imap_host, '') as imap_host,
       t.imap_port,
       coalesce(t.smtp_host, '') as smtp_host,
       t.smtp_port,
       (extract(EPOCH from t.updated_at) * 1000)::int8 updated_at,
       t.flow_id,
       t.domain_id,
       coalesce(t.auth_type, 'plain') as auth_type,
       t.params,
	   t.token
from call_center.cc_email_profile t
where t.id = :Id`, map[string]interface{}{
		"Id": id,
	})

	if err != nil {
		return nil, model.NewAppError("SqlEmailStore.GetProfile", "store.sql_email.get_profile.error", nil,
			err.Error(), extractCodeFromErr(err))
	}

	return profile, nil
}

func (s *SqlEmailStore) SetToken(id int, token *oauth2.Token) *model.AppError {
	data, _ := json.Marshal(token)
	_, err := s.GetMaster().Exec(`update call_center.cc_email_profile
set updated_at = now(),
    token = :Token
where id = :Id`, map[string]interface{}{
		"Id":    id,
		"Token": encryptJSONSchema(data, schemaTableEmailAccount, "token"),
	})

	if err != nil {
		return model.NewAppError("SqlEmailStore.SetToken", "store.sql_email.set_token.error", nil,
			err.Error(), extractCodeFromErr(err))
	}

	return nil
}

func (s *SqlEmailStore) GetProfileUpdatedAt(domainId int64, id int) (int64, *model.AppError) {
	updatedAt, err := s.GetMaster().SelectInt(`select (extract(EPOCH from updated_at) * 1000)::int8 updated_at
from call_center.cc_email_profile
where id = :Id and domain_id = :DomainId`, map[string]interface{}{
		"Id":       id,
		"DomainId": domainId,
	})

	if err != nil {
		return 0, model.NewAppError("SqlEmailStore.GetProfileUpdatedAt", "store.sql_email.get_profile_updated.error", nil,
			err.Error(), extractCodeFromErr(err))
	}

	return updatedAt, nil
}

func (s *SqlEmailStore) SetError(profileId int, appErr *model.AppError) *model.AppError {
	_, err := s.GetMaster().Exec(`update call_center.cc_email_profile
set fetch_err = :Err
where id = :Id`, map[string]interface{}{
		"Id":  profileId,
		"Err": appErr.DetailedError,
	})

	if err != nil {
		return model.NewAppError("SqlEmailStore.SetError", "store.sql_email_profile.set_error.error", nil,
			err.Error(), extractCodeFromErr(err))
	}

	return nil
}

func (s *SqlEmailStore) GerProperties(domainId int64, id *int64, messageId *string, mapRes model.Variables) (model.Variables, *model.AppError) {
	f := make([]string, 0, 0)

	for k, v := range mapRes {
		var val = ""
		switch v {
		case "html":
			val = "cid as " + model.MailCidKey
			f = append(f, val)
			val = fmt.Sprintf("coalesce(\"%s\"::text, '') as %s", v, pq.QuoteIdentifier(k))
			f = append(f, val)

		case "from", "to", "subject", "contact_ids", "owner_id",
			"cc", "sender", "reply_to", "in_reply_to", "body", "attachments", "message_id", "id":
			val = fmt.Sprintf("coalesce(\"%s\"::text, '') as %s", v, pq.QuoteIdentifier(k))
			f = append(f, val)
		}
	}

	var t *properties

	err := s.GetReplica().SelectOne(&t, `select row_to_json(t) variables
from (
    select `+strings.Join(f, ", ")+`
    from (
        select
            id::text as id,
			message_id,
            array_to_string("from", ',') as from,
            array_to_string("to", ',') as to,
            subject,
            array_to_string("cc", ',') as cc,
            array_to_string("sender", ',') as sender,
            array_to_string("reply_to", ',') as reply_to,
            in_reply_to,
            body,
            html,
			(select jsonb_agg(row_to_json(t)) 
			from (
				select f.id, f.name, f.size, f.mime_type as mime 
				from storage.files f
				where f.uuid = e.message_id
					and f.domain_id = :DomainId
                limit 40
			) t)::text as attachments,
			coalesce(array_to_json(contact_ids)::text, '') as contact_ids,
			coalesce(e.owner_id::text, '') as owner_id,
			e.cid
        from call_center.cc_email e
        where (id = :Id or message_id = :MessageId)
            and exists(select 1 from call_center.cc_email_profile p where p.domain_id = :DomainId and p.id = e.profile_id)
        order by e.created_at desc
        limit 1
     ) t
 ) t`, map[string]interface{}{
		"DomainId":  domainId,
		"Id":        id,
		"MessageId": messageId,
	})

	if err != nil {
		return nil, model.NewAppError("SqlEmailStore.Get", "store.sql_email.get.app_error", nil, err.Error(), extractCodeFromErr(err))
	}

	return t.Variables, nil
}

func (s *SqlEmailStore) SmtpSettings(domainId int64, search *model.SearchEntity) (*model.SmtSettings, *model.AppError) {
	var smptSettings *model.SmtSettings
	err := s.GetReplica().SelectOne(&smptSettings, `select jsonb_build_object('user', p.login, 'password', p.password) as auth,
       p.smtp_port                                                 as port,
       p.smtp_host                                                 as server,
       coalesce((p.params ->> 'insecure')::bool, false)            as tls,
       coalesce(p.auth_type, 'plain')                              as auth_type,
       p.params,
       p.token,
       p.id
from call_center.cc_email_profile p
where p.domain_id = :DomainId::int8
  and (p.id = :Id::int or p.name = :Name::varchar)
limit 1`, map[string]interface{}{
		"DomainId": domainId,
		"Id":       search.Id,
		"Name":     search.Name,
	})

	if err != nil {
		return nil, model.NewAppError("SqlEmailStore.SmtpSettings", "store.sql_email.smtp.settings.error", nil,
			err.Error(), extractCodeFromErr(err))
	}

	return smptSettings, nil
}

func (s *SqlEmailStore) SetContact(ctx context.Context, domainId int64, id string, contactIds []int64) *model.AppError {
	_, err := s.GetMaster().WithContext(ctx).Exec(`update call_center.cc_email
set contact_ids = :ContactIds 
where message_id = :Id`, map[string]interface{}{
		"ContactIds": pq.Array(contactIds),
		"Id":         id,
	})

	if err != nil {
		return model.NewAppError("SqlEmailStore.SetContact", "store.sql_email.set_contact", nil,
			err.Error(), extractCodeFromErr(err))
	}

	return nil
}

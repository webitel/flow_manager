package model

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"os"
	"regexp"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const (
	MailGmail   = "gmail"
	MailOutlook = "outlook"

	MailCidKey = "__cid"
)

type OAuth2Config struct {
	ClientId     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RedirectURL  string `json:"redirect_url"`
}

type MailParams struct {
	OAuth2   *OAuth2Config `json:"oauth2"`
	Insecure bool          `json:"insecure"`
}

const (
	MailAuthTypeOAuth2 = "oauth2"
)

type EmailCid int64

type Email struct {
	Id          int64    `json:"id" db:"id"`
	Direction   string   `json:"direction" db:"direction" `
	MessageId   string   `json:"message_id" db:"message_id"`
	Subject     string   `json:"subject" db:"subject"`
	ProfileId   int      `json:"profile_id" db:"profile_id"`
	From        []string `json:"from" db:"from"`
	To          []string `json:"to" db:"to"`
	Sender      []string `json:"sender" db:"sender"`
	ReplyTo     []string `json:"reply_to" db:"reply_to"`
	InReplyTo   string   `json:"in_reply_to" db:"in_reply_to"`
	CC          []string `json:"cc" db:"cc"`
	Body        []byte   `json:"body" db:"body"`
	HtmlBody    []byte   `json:"html_body" db:"html_body"`
	AttemptId   *int64   `json:"attempt_id" db:"attempt_id"`
	ContactIds  []int64  `json:"contactIds" db:"contact_ids"`
	OwnerId     *int64   `json:"ownerId" db:"owner_id"`
	Attachments []File
	Cid         map[string]EmailCid
}

const MailDirectionInbound string = "inbound"

func (e *Email) AddAttachment(attachment File) *Email {
	if e == nil {
		return nil
	}

	e.Attachments = append(e.Attachments, attachment)

	return e
}

func (e *Email) SetBody(text, html []byte) *Email {
	if e == nil {
		return nil
	}

	if text != nil {
		e.Body = text
	} else {
		e.Body = html
	}

	return e
}

func (e *Email) SetHTMLBody(html []byte) *Email {
	if e == nil {
		return nil
	}

	e.HtmlBody = html

	return e
}

func (e *Email) AddCID(cid string, fileID int) { e.Cid[cid] = EmailCid(fileID) }

type EmailAction struct {
	FlowId    int   `json:"flow_id"`
	AttemptId int64 `json:"attempt_id"`
}

type EmailConnection interface {
	Connection
	SchemaId() int
	Reply(text string) (*Email, *AppError)
	Email() *Email
}

// EmailEventConnection is an EmailConnection started by an email-service event;
// its ids come from the event, not from editable Flow variables.
type EmailEventConnection interface {
	EmailConnection
	EventId() string
	ThreadId() int64
	MessageId() int64
	InitialFromAddress() string
}

var emailRoutingAddress = regexp.MustCompile(`^[^[:space:]@<>(),;:"]+@[^[:space:]@<>(),;:"]+$`)

// NormalizeEmailRoutingAddress matches the minimal address guard used by Email join.
func NormalizeEmailRoutingAddress(address string) string {
	address = strings.ToLower(strings.TrimSpace(address))
	if !emailRoutingAddress.MatchString(address) {
		return ""
	}
	return address
}

// EmailLaunchConnection is an EmailConnection whose source waits for the Flow
// launch: the router reports it instead of starting the Flow in the background.
type EmailLaunchConnection interface {
	EmailConnection
	// MarkStarted is called right before the Flow starts; false means the source
	// gave up on the launch and the Flow must not start.
	MarkStarted() bool
	// ReportLaunch tells the source the Flow started (nil) or could not start.
	ReportLaunch(err *AppError)
	// FlowEnded is called once the started Flow has returned.
	FlowEnded()
}

type ReplyEmail struct {
}

type EmailProfileTask struct {
	Id        int   `json:"id" db:"id"`
	UpdatedAt int64 `json:"updated_at" db:"updated_at"`
}

type EmailProfile struct {
	Id        int           `json:"id" db:"id"`
	DomainId  int64         `json:"domain_id" db:"domain_id"`
	Name      string        `json:"name" db:"name"`
	FlowId    int           `json:"flow_id" db:"flow_id"`
	Login     string        `json:"login" db:"login"`
	Password  string        `json:"password" db:"password"`
	Mailbox   string        `json:"mailbox" db:"mailbox"`
	SmtpHost  string        `json:"smtp_host" db:"smtp_host"`
	SmtpPort  int           `json:"smtp_port" db:"smtp_port"`
	ImapHost  string        `json:"imap_host" db:"imap_host"`
	ImapPort  int           `json:"imap_port" db:"imap_port"`
	UpdatedAt int64         `json:"updated_at" db:"updated_at"`
	Params    *MailParams   `json:"params" db:"params"`
	Token     *oauth2.Token `json:"token" db:"token"`
	AuthType  string        `json:"auth_type" db:"auth_type"`
}

func (e *Email) CIDJson() *[]byte {
	if len(e.Cid) == 0 {
		return nil
	}
	j, _ := json.Marshal(e.Cid)
	return &j
}

func (p *EmailProfile) OAuthConfig() oauth2.Config {

	if p.Params != nil && p.Params.OAuth2 != nil {
		return OAuthConfig(p.ImapHost, p.Params.OAuth2)
	}

	return oauth2.Config{}
}

func (p *EmailProfile) Tls() bool {
	return p.Params != nil && p.Params.Insecure
}

func OAuthConfig(host string, config *OAuth2Config) oauth2.Config {
	if strings.Contains(host, MailGmail+".com") {
		return oauth2.Config{
			ClientID:     config.ClientId,
			ClientSecret: config.ClientSecret,
			Endpoint: oauth2.Endpoint{
				AuthURL:  "https://accounts.google.com/o/oauth2/v2/auth",
				TokenURL: "https://www.googleapis.com/oauth2/v4/token",
			},
			RedirectURL: config.RedirectURL, //"https://dev.webitel.com/endpoint/oauth2/outlook/callback",
			Scopes: []string{
				"https://mail.google.com/",
			},
		}
	} else if strings.Contains(host, "office365") && config != nil {
		return oauth2.Config{
			ClientID:     config.ClientId,
			ClientSecret: config.ClientSecret,
			Endpoint: oauth2.Endpoint{
				AuthURL:  "https://login.microsoftonline.com/organizations/oauth2/v2.0/authorize",
				TokenURL: "https://login.microsoftonline.com/organizations/oauth2/v2.0/token",
			},
			RedirectURL: config.RedirectURL,
			Scopes: []string{
				"https://outlook.office.com/User.Read",
				"https://outlook.office.com/IMAP.AccessAsUser.All",
				"https://outlook.office.com/SMTP.Send",
				"offline_access",
			},
		}
	}

	return oauth2.Config{}
}

func (e *Email) AttachmentIds() []int64 {
	l := len(e.Attachments)
	if l == 0 {
		return nil
	}
	ids := make([]int64, 0, l)
	for _, v := range e.Attachments {
		ids = append(ids, int64(v.Id))
	}

	return ids
}

var maxBigInt = big.NewInt(math.MaxInt64)

// GenerateMailID generates and returns a string suitable for an RFC 2822
// compliant Message-ID, e.g.:
// <1444789264909237300.3464.1819418242800517193@DESKTOP01>
//
// The following parameters are used to generate a Message-ID:
// - The nanoseconds since Epoch
// - The calling PID
// - A cryptographically random int64
// - The sending hostname
func GenerateMailID() (string, error) {
	t := time.Now().UnixNano()
	pid := os.Getpid()
	rint, err := rand.Int(rand.Reader, maxBigInt)
	if err != nil {
		return "", err
	}
	h, err := os.Hostname()
	// If we can't get the hostname, we'll use localhost
	if err != nil {
		h = "localhost.localdomain"
	}
	msgid := fmt.Sprintf("<%d.%d.%d@%s>", t, pid, rint, h)
	return msgid, nil
}

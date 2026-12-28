// Package keycloakevents reads the events of Keycloak's RabbitMQ provider
// (keycloak-to-rabbitmq) for core's consumer of core.keycloak: the legacy
// Keycloak JSON, and from 3.4.0 the same body as a CloudEvent in the AMQP
// binding's binary mode. Decode is the queue's events.Decoder
// (github.com/skylab-kulubu/skykit-go/events), Of reads back what it kept.
package keycloakevents

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/skylab-kulubu/skykit-go/events"
)

// Source is the source of an event of the provider before 3.4.0,
// which publishes no CloudEvents attributes: with the event's id it is the
// event's record in consumed_events. 3.4.0 publishes a CloudEvent in binary
// mode whose source is the realm's issuer (ADR-0071);
// the legacy format is read until the migration's last step drops it.
const Source = "/keycloak"

// TypePrefix is the reverse-DNS prefix of every Keycloak event type
// (com.yildizskylab.keycloak.register, ….admin.user.update).
const TypePrefix = "com.yildizskylab.keycloak."

// keycloakToken is a Keycloak event type, resource type or operation type
// (REGISTER, USER, CREATE): the provider puts them in its routing keys.
var keycloakToken = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// keycloakResourcePath is the resource path of an admin event on a user or a
// Group itself (users/<id>, groups/<id>), or on a user's membership of a
// Group (users/<id>/groups/<id>, a GROUP_MEMBERSHIP event): the only paths
// core keeps.
var keycloakResourcePath = regexp.MustCompile(`^(users|groups)/[0-9a-fA-F-]{36}$|^users/[0-9a-fA-F-]{36}/groups/[0-9a-fA-F-]{36}$`)

// Event is what core keeps of a Keycloak event: kinds and ids, never
// the IP address, the details (a sign-up's e-mail, a change's old and new
// address), the session or an admin event's representation, which the
// provider may still send.
type Event struct {
	// Admin is an admin event (KK.EVENT.ADMIN…): ResourceType and
	// OperationType say what changed. Otherwise a user event (KK.EVENT.CLIENT…)
	// whose Type says what happened.
	Admin         bool   `json:"admin,omitempty"`
	Type          string `json:"type,omitempty"`
	ResourceType  string `json:"resourceType,omitempty"`
	OperationType string `json:"operationType,omitempty"`
	RealmID       string `json:"realmId,omitempty"`
	ClientID      string `json:"clientId,omitempty"`
	UserID        string `json:"userId,omitempty"`
	// Realm is the realm's name from the routing key
	// (KK.EVENT.<ADMIN|CLIENT>.<realm>.…, its dots taken out by the
	// provider); empty when the delivery had no such key. RealmID is
	// Keycloak's id of the realm, which core does not know.
	Realm string `json:"realm,omitempty"`
	// ResourcePath is an admin event's users/<id>, groups/<id> or
	// users/<id>/groups/<id>; any other
	// path is left out.
	ResourcePath string `json:"resourcePath,omitempty"`
	// CredentialType is what an UPDATE_CREDENTIAL or a REMOVE_CREDENTIAL is
	// about: one of the credential types core knows, or CredentialOther.
	CredentialType string `json:"credentialType,omitempty"`
	// Failed is an event Keycloak sent with an error (…ERROR… in the routing
	// key): nothing changed.
	Failed bool `json:"failed,omitempty"`
}

// The credential types an event may name.
const (
	CredentialPassword    = "password"
	CredentialOTP         = "otp"
	CredentialPasskey     = "webauthn-passwordless"
	CredentialSecurityKey = "webauthn"
	// CredentialOther is any other type (recovery codes), or none.
	CredentialOther = "other"
)

// CredentialChange says whether the event is a person's credential added,
// changed (UPDATE_CREDENTIAL) or removed (REMOVE_CREDENTIAL).
func (e Event) CredentialChange() bool {
	return !e.Admin && (e.Type == "UPDATE_CREDENTIAL" || e.Type == "REMOVE_CREDENTIAL")
}

// SignInAccountChange says whether the event is a sign-in account of an
// identity provider linked to a person's account (FEDERATED_IDENTITY_LINK) or
// removed from it by them (REMOVE_FEDERATED_IDENTITY). A first sign-in that
// opens a new account is a REGISTER alone.
func (e Event) SignInAccountChange() bool {
	return !e.Admin && (e.Type == "FEDERATED_IDENTITY_LINK" || e.Type == "REMOVE_FEDERATED_IDENTITY")
}

// keycloakBody is the provider's JSON (Keycloak's Event or AdminEvent):
// keycloak-to-rabbitmq as it is, or SKY LAB's fork that leaves out the
// personal fields. Fields core does not read are ignored.
type keycloakBody struct {
	ID            *string         `json:"id"`
	Type          *string         `json:"type"`
	RealmID       *string         `json:"realmId"`
	ClientID      *string         `json:"clientId"`
	UserID        *string         `json:"userId"`
	Time          json.RawMessage `json:"time"`
	Error         *string         `json:"error"`
	ResourceType  *string         `json:"resourceType"`
	OperationType *string         `json:"operationType"`
	ResourcePath  *string         `json:"resourcePath"`
	Credential    *string         `json:"credentialType"`
}

// Decode reads an event of Keycloak's RabbitMQ provider (ADR-0071
// §5): Keycloak's own Event or AdminEvent JSON, not CloudEvents. An admin
// event has an operationType and a resourceType, a user event a type; each
// is an upper-case Keycloak name. The id is the event's id, else the
// message-id, else the body's SHA-256 (an older provider sends none:
// the same body is the same event). time, when it is Keycloak's
// milliseconds, is kept, and so is an admin event's resourcePath when it is
// users/<id>, groups/<id> or users/<id>/groups/<id> (any other path is left out, the event still
// read), and a credential event's credentialType (one core does not know is
// CredentialOther); any other field, and every personal one (ipAddress, details,
// sessionId, representation, authDetails), is left out. The realm's name is
// read from the routing key. The AMQP content-type, when set, must be
// application/json.
//
// A message of the provider 3.4.0 and later is a CloudEvent in the AMQP
// binding's binary mode (its cloudEvents_* headers; the body is the same
// Keycloak JSON): its id, source, type (com.yildizskylab.keycloak.…), time,
// subject and dataschema are the event's, and the body's id, when there,
// must be the same id.
func Decode(m events.Message) (events.Event, error) {
	if len(m.Body) > events.MaxBody {
		return events.Event{}, invalid("body of %d bytes is over %d", len(m.Body), events.MaxBody)
	}
	if m.ContentType != "" {
		media, _, err := mime.ParseMediaType(m.ContentType)
		if err != nil || media != "application/json" {
			return events.Event{}, invalid("content-type is not application/json")
		}
	}
	if events.HasBinaryAttributes(m.Headers) {
		ce, err := events.DecodeBinary(m)
		if err != nil {
			return events.Event{}, err
		}
		if !strings.HasPrefix(ce.Type, TypePrefix) {
			return events.Event{}, invalid("type is not a Keycloak event type")
		}
		legacy, err := decodeKeycloakBody(m)
		if err != nil {
			return events.Event{}, err
		}
		if body := keycloakBodyID(m); body != "" && body != ce.ID {
			return events.Event{}, invalid("the body's id is not the event's id")
		}
		if want := TypePrefix + strings.TrimPrefix(legacy.Type, "keycloak."); ce.Type != want {
			return events.Event{}, invalid("type does not match the body")
		}
		ce.Data = legacy.Data
		return ce, nil
	}
	event, err := decodeKeycloakBody(m)
	event.Legacy = err == nil
	return event, err
}

// keycloakBodyID is the id in a Keycloak body, empty when there is none.
func keycloakBodyID(m events.Message) string {
	var body struct {
		ID *string `json:"id"`
	}
	if json.Unmarshal(m.Body, &body) != nil {
		return ""
	}
	return text(body.ID)
}

// decodeKeycloakBody reads the provider's Keycloak JSON, the legacy way: the
// source is Source and the type keycloak.<type>.
func decodeKeycloakBody(m events.Message) (events.Event, error) {
	var body keycloakBody
	decoder := json.NewDecoder(bytes.NewReader(m.Body))
	if err := decoder.Decode(&body); err != nil {
		return events.Event{}, invalid("body is not a Keycloak event")
	}
	if decoder.More() {
		return events.Event{}, invalid("body has more than one JSON value")
	}
	kc := Event{
		RealmID: text(body.RealmID), ClientID: text(body.ClientID), UserID: text(body.UserID),
		Failed: text(body.Error) != "",
	}
	for _, field := range []struct{ name, value string }{{"realmId", kc.RealmID}, {"clientId", kc.ClientID}, {"userId", kc.UserID}} {
		if len(field.value) > events.MaxAttribute {
			return events.Event{}, invalid("%s is longer than %d bytes", field.name, events.MaxAttribute)
		}
	}
	kc.Realm = keycloakRealm(m.RoutingKey)
	event := events.Event{Source: Source, Subject: kc.UserID}
	if text(body.OperationType) != "" || text(body.ResourceType) != "" {
		kc.Admin = true
		kc.ResourceType, kc.OperationType = text(body.ResourceType), text(body.OperationType)
		if !keycloakToken.MatchString(kc.ResourceType) || !keycloakToken.MatchString(kc.OperationType) {
			return events.Event{}, invalid("an admin event's resourceType or operationType is not a Keycloak name")
		}
		event.Type = "keycloak.admin." + strings.ToLower(kc.ResourceType) + "." + strings.ToLower(kc.OperationType)
		if path := text(body.ResourcePath); keycloakResourcePath.MatchString(path) {
			kc.ResourcePath = path
		}
	} else {
		kc.Type = text(body.Type)
		if !keycloakToken.MatchString(kc.Type) {
			return events.Event{}, invalid("type is missing or not a Keycloak name")
		}
		event.Type = "keycloak." + strings.ToLower(kc.Type)
		if kc.CredentialChange() {
			switch credential := text(body.Credential); credential {
			case CredentialPassword, CredentialOTP, CredentialPasskey, CredentialSecurityKey:
				kc.CredentialType = credential
			default:
				kc.CredentialType = CredentialOther
			}
		}
	}
	switch id := text(body.ID); {
	case id != "":
		event.ID = id
	case m.MessageID != "":
		event.ID = m.MessageID
	default:
		sum := sha256.Sum256(m.Body)
		event.ID = "sha256:" + hex.EncodeToString(sum[:])
	}
	if len(event.ID) > events.MaxAttribute {
		return events.Event{}, invalid("id is longer than %d bytes", events.MaxAttribute)
	}
	if ms, err := strconv.ParseInt(string(bytes.TrimSpace(body.Time)), 10, 64); err == nil && ms > 0 {
		event.Time = time.UnixMilli(ms).UTC()
	}
	data, err := json.Marshal(kc)
	if err != nil {
		return events.Event{}, invalid("event cannot be kept")
	}
	event.Data = data
	return event, nil
}

// keycloakRealm is the realm word of the provider's routing key
// (KK.EVENT.ADMIN.<realm>.SUCCESS.USER.DELETE,
// KK.EVENT.CLIENT.<realm>.SUCCESS.<client>.REGISTER), empty for any other key.
func keycloakRealm(key string) string {
	words := strings.Split(key, ".")
	if len(words) < 5 || words[0] != "KK" || words[1] != "EVENT" || (words[2] != "ADMIN" && words[2] != "CLIENT") || len(words[3]) > events.MaxAttribute {
		return ""
	}
	return words[3]
}

// Of reads back what Decode kept of an event.
func Of(e events.Event) (Event, error) {
	var kc Event
	if e.Source != Source && !strings.HasPrefix(e.Type, TypePrefix) {
		return kc, errors.New("events: not a Keycloak event")
	}
	if err := json.Unmarshal(e.Data, &kc); err != nil {
		return kc, errors.New("events: not a Keycloak event")
	}
	return kc, nil
}

// text is a JSON string field, empty when it is absent or null.
func text(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

// invalid is a decoding failure: events.ErrInvalidEnvelope, which the
// consumer rejects to the queue's DLQ.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", events.ErrInvalidEnvelope, fmt.Sprintf(format, args...))
}

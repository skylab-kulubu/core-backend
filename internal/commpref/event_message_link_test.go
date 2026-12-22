package commpref

import "testing"

func TestEventMessageLink(t *testing.T) {
	c := Config{AccountCenterURL: DefaultAccountCenterURL}
	const query = "?kanal=email&kategori=event%3Amessages"
	if got := c.EventMessageLink(); got != DefaultAccountCenterURL+query {
		t.Fatal("missing event message focus")
	}
	c.AccountCenterURL = "https://my.example.test/iletisim?sekme=1&kanal=push&kategori=all&kategori=club%3Ahaber"
	if got := c.EventMessageLink(); got != "https://my.example.test/iletisim"+query+"&sekme=1" {
		t.Fatal("did not preserve the page or replace its focus")
	}
	// The new link must not expand which categories a News link may carry.
	cat := Event(KindMessages)
	if cat.Valid() || c.AccountCenterLink(ChannelEmail, cat) != c.AccountCenterURL {
		t.Fatal("event messages accepted as a news category")
	}
	for _, raw := range []string{"", "/relative", "javascript:alert(1)", "https://", "https://user@example.test", "https://%zz"} {
		if (Config{AccountCenterURL: raw}).EventMessageLink() != "" {
			t.Fatal("invalid account center address")
		}
	}
}

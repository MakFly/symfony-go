package sqlitetest

import (
	"testing"

	"github.com/MakFly/symfony-go/database"
	"github.com/MakFly/symfony-go/messenger/doctrinetransport/transporttest"
)

// The Messenger transport on Symfony's messenger_messages table, on SQLite.
func TestDoctrineTransport(t *testing.T) {
	transporttest.Run(t, func(t *testing.T) *database.DB { return open(t, "sqlite:messages.db") })
}

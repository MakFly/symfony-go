package mysqltest

import (
	"testing"

	"github.com/MakFly/symfony-go/messenger/doctrinetransport/transporttest"
)

// The Messenger transport on Symfony's messenger_messages table, against a
// real MySQL or MariaDB server.
func TestDoctrineTransport(t *testing.T) {
	transporttest.Run(t, open)
}

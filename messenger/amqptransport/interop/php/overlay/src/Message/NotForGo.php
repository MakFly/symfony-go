<?php

namespace App\Message;

/**
 * A class the Go application does not know: it parks the message in the
 * failure queue, where this application can still read it.
 */
final class NotForGo
{
    public function __construct(
        public readonly string $note,
    ) {
    }
}

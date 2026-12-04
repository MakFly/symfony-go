<?php

namespace App\Message;

/**
 * A class the Go service does not know: it parks it in the failure transport.
 */
final class NotForGo
{
    public function __construct(
        public readonly int $id,
        public readonly string $note,
    ) {
    }
}

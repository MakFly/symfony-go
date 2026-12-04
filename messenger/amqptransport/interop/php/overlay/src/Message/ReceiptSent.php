<?php

namespace App\Message;

/**
 * Published by the Symfony Go application, handled here.
 */
final class ReceiptSent
{
    public function __construct(
        public readonly int $orderId,
        public readonly int $sentAtMs,
    ) {
    }
}

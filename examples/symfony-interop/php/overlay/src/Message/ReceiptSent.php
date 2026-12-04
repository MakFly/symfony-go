<?php

namespace App\Message;

/**
 * Published by the Symfony Go service, handled by this application.
 */
final class ReceiptSent
{
    public function __construct(
        public readonly int $orderId,
        public readonly string $receiptId,
    ) {
    }
}

<?php

namespace App\Message;

/**
 * Published by the Symfony Go service, handled here.
 */
final class ReceiptSent
{
    public function __construct(
        public readonly int $orderId,
        public readonly string $receiptId,
    ) {
    }
}

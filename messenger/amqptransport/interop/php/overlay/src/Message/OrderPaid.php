<?php

namespace App\Message;

/**
 * Published here, handled by the Symfony Go application.
 */
final class OrderPaid
{
    public function __construct(
        public readonly int $orderId,
        public readonly int $sentAtMs,
    ) {
    }
}

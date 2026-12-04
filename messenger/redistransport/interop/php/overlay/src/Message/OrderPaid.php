<?php

namespace App\Message;

/**
 * Published by this application, handled by the Symfony Go service.
 */
final class OrderPaid
{
    public function __construct(
        public readonly int $orderId,
        public readonly string $email,
        public readonly int $amountCents,
    ) {
    }
}

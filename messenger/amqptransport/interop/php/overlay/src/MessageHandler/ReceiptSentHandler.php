<?php

namespace App\MessageHandler;

use App\Message\ReceiptSent;
use Symfony\Component\Messenger\Attribute\AsMessageHandler;

#[AsMessageHandler]
final class ReceiptSentHandler
{
    /** @var array<int, int> */
    private array $attempts = [];

    public function __invoke(ReceiptSent $message): void
    {
        $attempt = $this->attempts[$message->orderId] = ($this->attempts[$message->orderId] ?? 0) + 1;
        $elapsed = (int) (microtime(true) * 1000) - $message->sentAtMs;
        echo sprintf("PHP received ReceiptSent order=%d attempt=%d elapsed_ms=%d\n", $message->orderId, $attempt, $elapsed);
        // Order 77 fails once: Symfony retries a message the Go side sent.
        if (77 === $message->orderId && 1 === $attempt) {
            throw new \RuntimeException('order 77 fails on its first attempt');
        }
    }
}

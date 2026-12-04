<?php

namespace App\MessageHandler;

use App\Message\Job;
use App\Message\NotForGo;
use App\Message\ReceiptSent;
use Symfony\Component\Messenger\Attribute\AsMessageHandler;

/**
 * Each handler prints one line the run script counts.
 */
final class Handlers
{
    #[AsMessageHandler]
    public function receipt(ReceiptSent $message): void
    {
        fwrite(\STDOUT, sprintf("HANDLED php ReceiptSent %d %s %d\n", $message->orderId, $message->receiptId, (int) (microtime(true) * 1000)));
    }

    #[AsMessageHandler]
    public function job(Job $message): void
    {
        usleep(20_000);
        fwrite(\STDOUT, sprintf("HANDLED php Job %d\n", $message->id));
    }

    #[AsMessageHandler]
    public function notForGo(NotForGo $message): void
    {
        fwrite(\STDOUT, sprintf("HANDLED php NotForGo %d %s\n", $message->id, $message->note));
    }
}

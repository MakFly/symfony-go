<?php

namespace App\MessageHandler;

use App\Message\ReceiptSent;
use Doctrine\DBAL\Connection;
use Symfony\Component\Messenger\Attribute\AsMessageHandler;

#[AsMessageHandler]
final class ReceiptSentHandler
{
    public function __construct(private readonly Connection $connection)
    {
    }

    public function __invoke(ReceiptSent $message): void
    {
        $this->connection->insert('order_receipts', [
            'order_id' => $message->orderId,
            'receipt_id' => $message->receiptId,
        ]);
    }
}

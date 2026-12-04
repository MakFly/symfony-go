<?php

namespace App\MessageHandler;

use App\Message\NotForGo;
use Symfony\Component\Messenger\Attribute\AsMessageHandler;

#[AsMessageHandler]
final class NotForGoHandler
{
    public function __invoke(NotForGo $message): void
    {
        echo sprintf("PHP received NotForGo note=%s\n", $message->note);
    }
}

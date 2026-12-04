<?php

namespace App\Message;

/**
 * Handled by whichever worker, PHP or Go, gets it first.
 */
final class Job
{
    public function __construct(
        public readonly int $id,
    ) {
    }
}

<?php

namespace App\Command;

use App\Message\NotForGo;
use App\Message\OrderPaid;
use App\Message\ReceiptSent;
use Symfony\Component\Console\Attribute\AsCommand;
use Symfony\Component\Console\Command\Command;
use Symfony\Component\Console\Input\InputArgument;
use Symfony\Component\Console\Input\InputInterface;
use Symfony\Component\Console\Input\InputOption;
use Symfony\Component\Console\Output\OutputInterface;
use Symfony\Component\Messenger\MessageBusInterface;
use Symfony\Component\Messenger\Stamp\DelayStamp;

#[AsCommand(name: 'app:dispatch', description: 'Dispatches OrderPaid, ReceiptSent or NotForGo')]
final class DispatchCommand extends Command
{
    public function __construct(private readonly MessageBusInterface $bus)
    {
        parent::__construct();
    }

    protected function configure(): void
    {
        $this->addArgument('kind', InputArgument::REQUIRED, 'order, receipt or unknown');
        $this->addArgument('id', InputArgument::REQUIRED, 'The order number, or the note of NotForGo');
        $this->addOption('delay', null, InputOption::VALUE_REQUIRED, 'Delay in milliseconds', '0');
    }

    protected function execute(InputInterface $input, OutputInterface $output): int
    {
        $id = $input->getArgument('id');
        $now = (int) (microtime(true) * 1000);
        $message = match ($input->getArgument('kind')) {
            'order' => new OrderPaid((int) $id, $now),
            'receipt' => new ReceiptSent((int) $id, $now),
            'unknown' => new NotForGo($id),
        };
        $delay = (int) $input->getOption('delay');
        $this->bus->dispatch($message, $delay > 0 ? [new DelayStamp($delay)] : []);
        $output->writeln(sprintf('PHP dispatched %s %s delay_ms=%d', $message::class, $id, $delay));

        return Command::SUCCESS;
    }
}

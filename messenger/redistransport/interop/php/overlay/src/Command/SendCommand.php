<?php

namespace App\Command;

use App\Message\Job;
use App\Message\NotForGo;
use App\Message\OrderPaid;
use Symfony\Component\Console\Attribute\AsCommand;
use Symfony\Component\Console\Command\Command;
use Symfony\Component\Console\Input\InputArgument;
use Symfony\Component\Console\Input\InputInterface;
use Symfony\Component\Console\Input\InputOption;
use Symfony\Component\Console\Output\OutputInterface;
use Symfony\Component\Messenger\MessageBusInterface;
use Symfony\Component\Messenger\Stamp\DelayStamp;

#[AsCommand(name: 'app:send', description: 'Dispatches messages: order, job or notforgo, ids from..to')]
final class SendCommand extends Command
{
    public function __construct(private readonly MessageBusInterface $bus)
    {
        parent::__construct();
    }

    protected function configure(): void
    {
        $this
            ->addArgument('type', InputArgument::REQUIRED, 'order, job or notforgo')
            ->addArgument('from', InputArgument::REQUIRED, 'First id')
            ->addArgument('to', InputArgument::OPTIONAL, 'Last id (default: from)')
            ->addOption('delay', null, InputOption::VALUE_REQUIRED, 'Delay in milliseconds', '0');
    }

    protected function execute(InputInterface $input, OutputInterface $output): int
    {
        $from = (int) $input->getArgument('from');
        $to = (int) ($input->getArgument('to') ?? $from);
        $delay = (int) $input->getOption('delay');
        $stamps = $delay > 0 ? [new DelayStamp($delay)] : [];
        for ($id = $from; $id <= $to; ++$id) {
            $message = match ($input->getArgument('type')) {
                'order' => new OrderPaid($id, sprintf('customer%d@example.com', $id), 1990),
                'job' => new Job($id),
                'notforgo' => new NotForGo($id, 'only PHP reads this'),
            };
            $this->bus->dispatch($message, $stamps);
        }
        $output->writeln(sprintf('SENT %s %d..%d delay=%d at=%d', $input->getArgument('type'), $from, $to, $delay, (int) (microtime(true) * 1000)));

        return Command::SUCCESS;
    }
}

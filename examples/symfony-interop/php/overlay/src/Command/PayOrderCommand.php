<?php

namespace App\Command;

use App\Message\OrderPaid;
use Symfony\Component\Console\Attribute\AsCommand;
use Symfony\Component\Console\Command\Command;
use Symfony\Component\Console\Input\InputArgument;
use Symfony\Component\Console\Input\InputInterface;
use Symfony\Component\Console\Output\OutputInterface;
use Symfony\Component\Messenger\MessageBusInterface;

#[AsCommand(name: 'app:order:pay', description: 'Marks an order as paid and tells the other services')]
final class PayOrderCommand extends Command
{
    public function __construct(private readonly MessageBusInterface $bus)
    {
        parent::__construct();
    }

    protected function configure(): void
    {
        $this->addArgument('id', InputArgument::REQUIRED, 'The order number');
    }

    protected function execute(InputInterface $input, OutputInterface $output): int
    {
        $id = (int) $input->getArgument('id');
        $this->bus->dispatch(new OrderPaid($id, sprintf('customer%d@example.com', $id), 1990));
        $output->writeln(sprintf('Order %d is paid: OrderPaid dispatched.', $id));

        return Command::SUCCESS;
    }
}

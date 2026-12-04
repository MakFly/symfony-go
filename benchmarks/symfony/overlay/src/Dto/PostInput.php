<?php

namespace App\Dto;

use Symfony\Component\Validator\Constraints as Assert;

final class PostInput
{
    public function __construct(
        #[Assert\NotBlank]
        #[Assert\Length(max: 120)]
        public string $title = '',

        #[Assert\NotBlank]
        public string $body = '',
    ) {
    }
}

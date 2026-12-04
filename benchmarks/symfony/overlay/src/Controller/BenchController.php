<?php

namespace App\Controller;

use App\Dto\PostInput;
use App\Repository\PostRepository;
use Symfony\Bundle\FrameworkBundle\Controller\AbstractController;
use Symfony\Component\HttpFoundation\JsonResponse;
use Symfony\Component\HttpFoundation\Response;
use Symfony\Component\HttpKernel\Attribute\MapRequestPayload;
use Symfony\Component\Routing\Attribute\Route;

/**
 * The Symfony side of the benchmark: the same routes, templates, validation
 * rules and database query as the Symfony Go application in ../goapp.
 */
final class BenchController extends AbstractController
{
    private static int $handled = 0;

    #[Route('/plaintext', name: 'plaintext', methods: ['GET'])]
    public function plaintext(): Response
    {
        return new Response('Hello, World!', 200, ['Content-Type' => 'text/plain; charset=UTF-8']);
    }

    #[Route('/json', name: 'json', methods: ['GET'])]
    public function jsonAction(): JsonResponse
    {
        return new JsonResponse(['message' => 'Hello, World!']);
    }

    #[Route('/hello/{name}', name: 'hello', methods: ['GET'])]
    public function hello(string $name): Response
    {
        return $this->render('hello.html.twig', ['name' => $name]);
    }

    #[Route('/posts', name: 'posts', methods: ['GET'])]
    public function posts(PostRepository $posts): Response
    {
        return $this->render('posts/index.html.twig', [
            'posts' => $posts->findBy(['published' => true], ['createdAt' => 'DESC', 'id' => 'DESC'], 20),
        ]);
    }

    #[Route('/posts/{slug}', name: 'post', methods: ['GET'])]
    public function post(string $slug, PostRepository $posts): Response
    {
        $post = $posts->findOneBy(['slug' => $slug, 'published' => true]);
        if (null === $post) {
            throw $this->createNotFoundException('Post not found');
        }

        return $this->render('posts/show.html.twig', ['post' => $post]);
    }

    #[Route('/api/validate', name: 'validate', methods: ['POST'])]
    public function validate(#[MapRequestPayload] PostInput $input): JsonResponse
    {
        return new JsonResponse(['valid' => true, 'title' => $input->title]);
    }

    /**
     * Tells which FrankenPHP mode is really serving: in worker mode the
     * kernel stays in memory, so the counter keeps growing; in classic mode
     * every request starts from scratch and it is always 1.
     */
    #[Route('/_mode', name: 'mode', methods: ['GET'])]
    public function mode(): JsonResponse
    {
        return new JsonResponse(['handled_by_this_kernel' => ++self::$handled]);
    }
}

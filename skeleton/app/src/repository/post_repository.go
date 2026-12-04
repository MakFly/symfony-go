// Package repository holds the repositories of the application: how
// entities are read from and written to the database.
// Symfony: src/Repository/.
package repository

import (
	"context"

	"github.com/MakFly/symfony-go/database"
	"github.com/MakFly/symfony-go/skeleton/app/src/entity"
)

// PostRepository gives access to the posts. It embeds the generic
// repository — Find, FindBy, FindOneBy, Count, Save, Delete… — and adds the
// queries of the application. Symfony: a ServiceEntityRepository.
type PostRepository struct {
	*database.Repository[entity.Post]
}

// NewPostRepository is registered in config/services.go.
func NewPostRepository(db *database.DB) (*PostRepository, error) {
	base, err := database.NewRepository[entity.Post](db, "posts")
	if err != nil {
		return nil, err
	}
	return &PostRepository{Repository: base}, nil
}

// FindPublished returns the published posts, most recent first.
func (r *PostRepository) FindPublished(ctx context.Context) ([]*entity.Post, error) {
	return r.FindBy(ctx, database.Criteria{"published": true},
		database.OrderBy("created_at", database.Desc), database.OrderBy("id", database.Desc))
}

// FindPublishedBySlug returns a published post, or database.ErrNotFound.
func (r *PostRepository) FindPublishedBySlug(ctx context.Context, slug string) (*entity.Post, error) {
	return r.FindOneBy(ctx, database.Criteria{"slug": slug, "published": true})
}

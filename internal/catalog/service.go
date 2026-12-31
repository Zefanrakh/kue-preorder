package catalog

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/Zefanrakh/kue-preorder/internal/identity"
	"github.com/Zefanrakh/kue-preorder/internal/platform/apperr"
	"github.com/Zefanrakh/kue-preorder/internal/platform/clock"
)

// PrincipalSource tells who is calling; identity.Service implements it.
type PrincipalSource interface {
	Principal(ctx context.Context) (identity.Principal, error)
}

// Photos vouches for a product photo's path; media.Service implements it.
type Photos interface {
	// CheckProductPhoto returns nil when path is a product photo uploaded to
	// tenantID, and apperr.ErrNotFound otherwise.
	CheckProductPhoto(ctx context.Context, tenantID uuid.UUID, path string) error
}

// Service is the catalog's application service. Every method authorizes the
// caller, normalizes and validates input, and works in the caller's tenant.
type Service struct {
	repo       Repository
	principals PrincipalSource
	photos     Photos
	tx         Transactor
	clock      clock.Clock
}

// Transactor runs a unit of work in one transaction; *db.DB implements it.
type Transactor interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
}

// NewService returns a Service storing through repo.
func NewService(repo Repository, principals PrincipalSource, photos Photos, tx Transactor, clk clock.Clock) *Service {
	return &Service{repo: repo, principals: principals, photos: photos, tx: tx, clock: clk}
}

// ListProducts returns every product, active or not. Staff only.
func (s *Service) ListProducts(ctx context.Context) ([]Product, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleProducts, identity.ActionRead)
	if err != nil {
		return nil, err
	}
	return s.repo.ListProducts(ctx, p.TenantID)
}

// CreateProduct adds a product. Owners only.
func (s *Service) CreateProduct(ctx context.Context, in ProductInput) (Product, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleProducts, identity.ActionCreate)
	if err != nil {
		return Product{}, err
	}
	in = in.normalize()
	if err := in.validate(); err != nil {
		return Product{}, err
	}
	var out Product
	err = s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.checkPhoto(ctx, p.TenantID, in.ImagePath); err != nil {
			return err
		}
		out, err = s.repo.CreateProduct(ctx, p.TenantID, in, s.clock.Now())
		return err
	})
	return out, err
}

// UpdateProduct replaces a product's editable fields. Owners only, with a
// second factor.
func (s *Service) UpdateProduct(ctx context.Context, id uuid.UUID, in ProductInput) (Product, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleProducts, identity.ActionUpdate)
	if err != nil {
		return Product{}, err
	}
	in = in.normalize()
	if err := in.validate(); err != nil {
		return Product{}, err
	}
	var out Product
	err = s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.checkPhoto(ctx, p.TenantID, in.ImagePath); err != nil {
			return err
		}
		out, err = s.repo.UpdateProduct(ctx, p.TenantID, id, in, s.clock.Now())
		return err
	})
	return out, err
}

// checkPhoto accepts no photo, or a product photo uploaded to the tenant
// (§9.10). Anything else would show another shop's photo, or none at all.
// It runs in the transaction that writes the path: the upload stays held
// until it commits, so the photo cleanup cannot delete it meanwhile (#96).
func (s *Service) checkPhoto(ctx context.Context, tenantID uuid.UUID, path string) error {
	if path == "" {
		return nil
	}
	err := s.photos.CheckProductPhoto(ctx, tenantID, path)
	if errors.Is(err, apperr.ErrNotFound) {
		return &apperr.ValidationError{Fields: map[string]string{"image_path": "Foto tidak ditemukan. Upload ulang fotonya."}}
	}
	return err
}

// ListVariants returns the variants of a product. Staff only.
func (s *Service) ListVariants(ctx context.Context, productID uuid.UUID) ([]Variant, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleVariants, identity.ActionRead)
	if err != nil {
		return nil, err
	}
	return s.repo.ListVariants(ctx, p.TenantID, productID)
}

// CreateVariant adds a variant of a product with its first price. Owners
// only, with a second factor.
func (s *Service) CreateVariant(ctx context.Context, productID uuid.UUID, in VariantInput, priceIDR int64) (Variant, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleVariants, identity.ActionCreate)
	if err != nil {
		return Variant{}, err
	}
	in = in.normalize()
	if err := joinValidation(requireID(productID, "product_id", "Pilih produknya."), in.validate(), validatePrice(priceIDR)); err != nil {
		return Variant{}, err
	}
	return s.repo.CreateVariant(ctx, p.TenantID, productID, in, priceIDR, s.clock.Now())
}

// UpdateVariant replaces a variant's editable fields; the price and the
// product stay. Owners only, with a second factor.
func (s *Service) UpdateVariant(ctx context.Context, id uuid.UUID, in VariantInput) (Variant, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleVariants, identity.ActionUpdate)
	if err != nil {
		return Variant{}, err
	}
	in = in.normalize()
	if err := in.validate(); err != nil {
		return Variant{}, err
	}
	return s.repo.UpdateVariant(ctx, p.TenantID, id, in, s.clock.Now())
}

// ChangeVariantPrice sets a new price and records who changed it, when, from
// what, and why (§22). The reason is required. Owners only, with a second
// factor.
func (s *Service) ChangeVariantPrice(ctx context.Context, id uuid.UUID, priceIDR int64, reason string) (Variant, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleVariants, identity.ActionChangePrice)
	if err != nil {
		return Variant{}, err
	}
	c := PriceChange{TenantID: p.TenantID, VariantID: id, ActorID: p.AuthUserID, PriceIDR: priceIDR, Reason: reason, At: s.clock.Now()}
	if err := c.validate(); err != nil {
		return Variant{}, err
	}
	return s.repo.ChangeVariantPrice(ctx, c)
}

// ListComponents returns every component. Staff only.
func (s *Service) ListComponents(ctx context.Context) ([]Component, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleComponents, identity.ActionRead)
	if err != nil {
		return nil, err
	}
	return s.repo.ListComponents(ctx, p.TenantID)
}

// CreateComponent adds a component. Owners and the kitchen.
func (s *Service) CreateComponent(ctx context.Context, in ComponentInput) (Component, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleComponents, identity.ActionCreate)
	if err != nil {
		return Component{}, err
	}
	in = in.normalize()
	if err := in.validate(); err != nil {
		return Component{}, err
	}
	return s.repo.CreateComponent(ctx, p.TenantID, in, s.clock.Now())
}

// UpdateComponent replaces a component's editable fields. Owners and the kitchen.
func (s *Service) UpdateComponent(ctx context.Context, id uuid.UUID, in ComponentInput) (Component, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleComponents, identity.ActionUpdate)
	if err != nil {
		return Component{}, err
	}
	in = in.normalize()
	if err := in.validate(); err != nil {
		return Component{}, err
	}
	return s.repo.UpdateComponent(ctx, p.TenantID, id, in, s.clock.Now())
}

// ListIngredients returns every ingredient. Staff only.
func (s *Service) ListIngredients(ctx context.Context) ([]Ingredient, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleIngredients, identity.ActionRead)
	if err != nil {
		return nil, err
	}
	return s.repo.ListIngredients(ctx, p.TenantID)
}

// CreateIngredient adds an ingredient. Owners and the kitchen.
func (s *Service) CreateIngredient(ctx context.Context, in IngredientInput) (Ingredient, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleIngredients, identity.ActionCreate)
	if err != nil {
		return Ingredient{}, err
	}
	in = in.normalize()
	if err := in.validate(); err != nil {
		return Ingredient{}, err
	}
	return s.repo.CreateIngredient(ctx, p.TenantID, in, s.clock.Now())
}

// UpdateIngredient replaces an ingredient's editable fields. Owners and the kitchen.
func (s *Service) UpdateIngredient(ctx context.Context, id uuid.UUID, in IngredientInput) (Ingredient, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleIngredients, identity.ActionUpdate)
	if err != nil {
		return Ingredient{}, err
	}
	in = in.normalize()
	if err := in.validate(); err != nil {
		return Ingredient{}, err
	}
	return s.repo.UpdateIngredient(ctx, p.TenantID, id, in, s.clock.Now())
}

// ListSuppliers returns every supplier. Staff only.
func (s *Service) ListSuppliers(ctx context.Context) ([]Supplier, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleSuppliers, identity.ActionRead)
	if err != nil {
		return nil, err
	}
	return s.repo.ListSuppliers(ctx, p.TenantID)
}

// CreateSupplier adds a supplier. Owners only.
func (s *Service) CreateSupplier(ctx context.Context, in SupplierInput) (Supplier, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleSuppliers, identity.ActionCreate)
	if err != nil {
		return Supplier{}, err
	}
	in = in.normalize()
	if err := in.validate(); err != nil {
		return Supplier{}, err
	}
	return s.repo.CreateSupplier(ctx, p.TenantID, in, s.clock.Now())
}

// UpdateSupplier replaces a supplier's editable fields. Owners only.
func (s *Service) UpdateSupplier(ctx context.Context, id uuid.UUID, in SupplierInput) (Supplier, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModuleSuppliers, identity.ActionUpdate)
	if err != nil {
		return Supplier{}, err
	}
	in = in.normalize()
	if err := in.validate(); err != nil {
		return Supplier{}, err
	}
	return s.repo.UpdateSupplier(ctx, p.TenantID, id, in, s.clock.Now())
}

// ListPacks returns the packs an ingredient is sold in, the default first. Staff only.
func (s *Service) ListPacks(ctx context.Context, ingredientID uuid.UUID) ([]Pack, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModulePacks, identity.ActionRead)
	if err != nil {
		return nil, err
	}
	return s.repo.ListPacks(ctx, p.TenantID, ingredientID)
}

// CreatePack adds a pack of an ingredient, not yet the default. Owners only.
func (s *Service) CreatePack(ctx context.Context, ingredientID uuid.UUID, in PackInput) (Pack, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModulePacks, identity.ActionCreate)
	if err != nil {
		return Pack{}, err
	}
	in = in.normalize()
	if err := joinValidation(requireID(ingredientID, "ingredient_id", "Pilih bahannya."), in.validate()); err != nil {
		return Pack{}, err
	}
	return s.repo.CreatePack(ctx, p.TenantID, ingredientID, in, s.clock.Now())
}

// UpdatePack replaces a pack's editable fields; its ingredient stays. Owners only.
func (s *Service) UpdatePack(ctx context.Context, id uuid.UUID, in PackInput) (Pack, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModulePacks, identity.ActionUpdate)
	if err != nil {
		return Pack{}, err
	}
	in = in.normalize()
	if err := in.validate(); err != nil {
		return Pack{}, err
	}
	return s.repo.UpdatePack(ctx, p.TenantID, id, in, s.clock.Now())
}

// SetDefaultPack makes a pack the one its ingredient's shopping list rounds
// to, replacing any other default. Owners only.
func (s *Service) SetDefaultPack(ctx context.Context, id uuid.UUID) (Pack, error) {
	p, err := identity.Authorize(ctx, s.principals, identity.ModulePacks, identity.ActionUpdate)
	if err != nil {
		return Pack{}, err
	}
	return s.repo.SetDefaultPack(ctx, p.TenantID, id, s.clock.Now())
}

// requireID checks that a parent record was chosen.
func requireID(id uuid.UUID, field, msg string) error {
	f := fields{}
	f.Check(id != uuid.Nil, field, msg)
	return f.Err()
}

// joinValidation merges the field errors of several checks into one.
func joinValidation(errs ...error) error {
	return apperr.Join(errs...)
}

CREATE TRIGGER IF NOT EXISTS listing_catalog_cleanup
AFTER DELETE ON Listing
BEGIN
    DELETE FROM CashConvertersDetailJob WHERE listingId = old.id;
    DELETE FROM CashConvertersSearchDoc WHERE listingId = old.id;
    DELETE FROM CashConvertersListingMeta WHERE listingId = old.id;
END;

-- A refund points at the payment it gives money back for, so the system
-- knows how much of each payment is left to refund and through which
-- provider charge.

-- +goose Up
ALTER TABLE payments ADD COLUMN refund_of bigint REFERENCES payments(id);
ALTER TABLE payments ADD CONSTRAINT payments_refund_of_check
    CHECK ((kind = 'refund') = (refund_of IS NOT NULL));
CREATE INDEX payments_refund_of_idx ON payments (refund_of) WHERE refund_of IS NOT NULL;

-- +goose Down
ALTER TABLE payments DROP COLUMN refund_of;

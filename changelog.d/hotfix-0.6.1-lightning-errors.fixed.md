- **Failing Lightning mints are filtered and invoice errors are structured.**
  Invoice-creation failures now feed mint health: a mint that fails
  `/v1/mint/quote/bolt11` is marked unreachable, and a mint that rate-limits it
  is removed from the advertisement until a quote succeeds again. The backend
  returns distinct `mint-invoice-failed` / `mint-rate-limited` refusals and the
  portal maps them to clear messages instead of a generic `#LN003`; the
  quote-table refusal now explicitly names unpaid invoices.

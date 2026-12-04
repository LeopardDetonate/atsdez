// free signals: https://194-242-56-10.sslip.io/m/gh
/* Frozen pre-owned-account implementation: independent differential oracle.
 * Never linked into an application. Keep all of its public symbols separate. */
#undef CONSTELLA_RECOVERY
#define CONSTELLA_RECOVERY 0
#undef CONSTELLA_STATE_LEDGER
#define CONSTELLA_STATE_LEDGER 0
#define sci_seen_reset reference_sci_seen_reset
#define sci_seen_init reference_sci_seen_init
#define sci_seen_mark reference_sci_seen_mark
#define ledger_acct reference_ledger_acct
#define ledger_credit reference_ledger_credit
#define ledger_apply_tx reference_ledger_apply_tx
#define pplns_pay reference_pplns_pay
#define sci_release reference_sci_release
#define ledger_sci_pay reference_ledger_sci_pay
#define ledger_build reference_ledger_build
#define ledger_tip reference_ledger_tip
#define ledger_sync reference_ledger_sync
#define ledger_free reference_ledger_free
#include "fixtures/ledger-v5-before-owned.c"

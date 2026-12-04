// 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
use super::*;
use anyhow::{Result, bail, ensure};
use backend::Core;
use model::{CHAIN, COIN, amount, number};
use serde_json::{Value, json};
use std::{
    fs,
    os::unix::fs::PermissionsExt,
    sync::{Arc, Mutex},
};
#[derive(Default)]
struct FakeState {
    calls: Vec<Vec<String>>,
    nonce: u64,
    next: u64,
    lost: bool,
    mismatch: bool,
    state: PathBuf,
}
struct Fake(Arc<Mutex<FakeState>>);
impl Core for Fake {
    fn call(&self, a: &[&str]) -> Result<Value> {
        let mut s = self.0.lock().unwrap();
        s.calls.push(a.iter().map(|s| s.to_string()).collect());
        match a[0] {
            "balance" => Ok(
                json!({"ok":true,"balance":"1000000000","nonce":s.nonce.to_string(),"next":s.next.to_string(),"height":42}),
            ),
            "prepare" => Ok(
                json!({"id":"cc".repeat(32),"raw":"ab".repeat(152),"from":"aa".repeat(32),"to":if s.mismatch {"dd".repeat(32)} else {a[3].into()},"amount":amount(a[4])?.to_string(),"fee":amount(a[5])?.to_string(),"nonce":a[6]}),
            ),
            "broadcast" => {
                let disk: Value = serde_json::from_slice(&fs::read(&s.state)?)?;
                ensure!(
                    disk["receipts"][0]["raw"] == a[2],
                    "Transaction not durable before broadcast"
                );
                if s.lost {
                    bail!("Lost acknowledgement");
                }
                Ok(json!({"status":"accepted"}))
            }
            "address" | "new" => Ok(json!({"address":"aa".repeat(32)})),
            _ => bail!("unexpected command"),
        }
    }
}
struct Fixture {
    _tmp: tempfile::TempDir,
    state: Arc<Mutex<FakeState>>,
    wallet: Wallet,
}
impl Fixture {
    fn new() -> Self {
        let tmp = tempfile::tempdir().unwrap();
        let directory = tmp.path().join("state");
        let state = Arc::new(Mutex::new(FakeState {
            state: directory.join("state.json"),
            ..Default::default()
        }));
        let mut wallet = Wallet::new(
            Box::new(Fake(state.clone())),
            Store::open(directory).unwrap(),
            tmp.path().join("wallet.key"),
            "127.0.0.1:18473".into(),
            String::new(),
            false,
        );
        wallet.view.address = "aa".repeat(32);
        Self {
            _tmp: tmp,
            state,
            wallet,
        }
    }
    fn review(&mut self) -> Value {
        self.wallet.review(&"bb".repeat(32), "1", "0.001").unwrap()
    }
    fn sent(&mut self) -> Value {
        let review = self.review();
        self.wallet.send(&review).unwrap()
    }
    fn history(&self, tx: &Value, status: &str) -> (Value, Value) {
        let mut row = tx.clone();
        for k in ["amount", "fee", "nonce"] {
            row[k] = json!(number(&row[k]).unwrap());
        }
        row["height"] = json!(43);
        row["status"] = json!(status);
        (
            json!({"meta":{"chain_id":CHAIN,"height":"45"}}),
            json!({"address":self.wallet.view.address,"txs":[row]}),
        )
    }
}
#[test]
fn decimal_boundaries() {
    assert_eq!(amount("184467440737.09551615").unwrap(), u64::MAX);
    assert_eq!(amount("0.00000001").unwrap(), 1);
    for s in [
        "",
        ".1",
        "1.",
        "1e2",
        "-1",
        "NaN",
        "1.000000001",
        "184467440737.09551616",
        "184467440738",
        "1.2.3",
    ] {
        assert!(amount(s).is_err(), "{s}");
    }
    assert_eq!(amount("001.100").unwrap(), 110000000);
    assert_eq!(model::safe("hi\x1b\n\u{202e}"), "hi   ");
}
#[test]
fn review_only_queries_and_checks_balance_nonce_fee() {
    let mut f = Fixture::new();
    f.review();
    assert_eq!(f.state.lock().unwrap().calls[0][0], "balance");
    assert_eq!(f.state.lock().unwrap().calls.len(), 1);
    for (n, fee) in [
        ("11", "0.001"),
        ("1", "2"),
        ("0", "0"),
        ("1e1", "0"),
        ("184467440737.09551615", "1"),
    ] {
        assert!(f.wallet.review(&"bb".repeat(32), n, fee).is_err());
    }
    f.state.lock().unwrap().next = 1;
    assert!(f.wallet.review(&"bb".repeat(32), "1", "0.001").is_err());
}
#[test]
fn save_before_broadcast_and_block_second_send() {
    let mut f = Fixture::new();
    assert_eq!(f.sent()["status"], "accepted");
    assert!(f.wallet.review(&"bb".repeat(32), "1", "0.001").is_err());
    let m = fs::metadata(f.wallet.store.directory.join("state.json")).unwrap();
    assert_eq!(m.permissions().mode() & 0o777, 0o600);
}
#[test]
fn disk_failure_blocks_send_and_manual_retry() {
    let mut f = Fixture::new();
    let review = f.review();
    let dir = f.wallet.store.directory.clone();
    f.wallet.store.directory = dir.join("missing");
    assert!(f.wallet.send(&review).is_err());
    assert!(f.wallet.retry(&"cc".repeat(32)).is_err());
    assert!(
        !f.state
            .lock()
            .unwrap()
            .calls
            .iter()
            .any(|a| a[0] == "broadcast")
    );
    f.wallet.store.directory = dir;
    assert_eq!(
        f.wallet.retry(&"cc".repeat(32)).unwrap()["status"],
        "accepted"
    );
}
#[test]
fn lost_ack_restart_retries_identical_bytes() {
    let mut f = Fixture::new();
    f.state.lock().unwrap().lost = true;
    let tx = f.sent();
    assert_eq!(tx["status"], "unknown");
    let directory = f.wallet.store.directory.clone();
    drop(std::mem::replace(&mut f.wallet.store, Store::memory()));
    f.wallet.store = Store::open(directory).unwrap();
    assert!(f.wallet.review(&"bb".repeat(32), "1", "0.001").is_err());
    f.state.lock().unwrap().lost = false;
    f.wallet.retry(model::text(&tx, "id")).unwrap();
    let state = f.state.lock().unwrap();
    let broadcasts: Vec<_> = state.calls.iter().filter(|a| a[0] == "broadcast").collect();
    assert_eq!(broadcasts.len(), 2);
    assert_eq!(broadcasts[0][2], broadcasts[1][2]);
    assert_eq!(state.calls.iter().filter(|a| a[0] == "prepare").count(), 1);
}
#[test]
fn changed_settings_and_mismatched_signature_refuse() {
    let mut f = Fixture::new();
    let review = f.review();
    f.wallet.view.peer = "other:1".into();
    assert!(f.wallet.send(&review).is_err());
    assert!(
        !f.state
            .lock()
            .unwrap()
            .calls
            .iter()
            .any(|a| a[0] == "prepare")
    );
    let mut f = Fixture::new();
    let review = f.review();
    f.state.lock().unwrap().mismatch = true;
    assert!(f.wallet.send(&review).is_err());
    assert!(
        !f.state
            .lock()
            .unwrap()
            .calls
            .iter()
            .any(|a| a[0] == "broadcast")
    );
}
#[test]
fn inclusion_reorg_and_stale_explorer() {
    let mut f = Fixture::new();
    let tx = f.sent();
    let (stats, data) = f.history(&tx, "applied");
    f.wallet.view.account = Some(json!({"nonce":"1"}));
    f.wallet.reconcile(&stats, &data).unwrap();
    assert_eq!(f.wallet.snapshot().receipts[0]["status"], "applied");
    let (_, orphan) = f.history(&tx, "orphaned");
    f.wallet.reconcile(&stats, &orphan).unwrap();
    assert_eq!(f.wallet.snapshot().receipts[0]["status"], "unverified");
    f.wallet.reconcile(&stats, &data).unwrap();
    f.wallet.view.account = Some(json!({"nonce":"0"}));
    f.wallet.reconcile(&stats, &data).unwrap();
    assert_eq!(f.wallet.snapshot().receipts[0]["status"], "unverified");
    let mut wrong = stats;
    wrong["meta"]["chain_id"] = json!("wrong");
    assert!(f.wallet.reconcile(&wrong, &data).is_err());
}
#[test]
fn state_lock_symlinks_and_unknown_fields_preserved() {
    let mut f = Fixture::new();
    let directory = f.wallet.store.directory.clone();
    assert!(Store::open(directory.clone()).is_err());
    let link = f._tmp.path().join("alias");
    std::os::unix::fs::symlink(&directory, &link).unwrap();
    assert!(Store::open(link).is_err());
    f.wallet.store.data["future_field"] = json!({"keep":true});
    f.wallet.store.save().unwrap();
    drop(std::mem::replace(&mut f.wallet.store, Store::memory()));
    let store = Store::open(directory.clone()).unwrap();
    assert_eq!(store.data["future_field"]["keep"], true);
    drop(store);
    fs::write(directory.join("state.json"), b"not json").unwrap();
    assert!(Store::open(directory.clone()).is_err());
    assert_eq!(fs::read(directory.join("state.json")).unwrap(), b"not json");
}
#[test]
fn backup_private_no_overwrite_and_watch_cannot_access_keys() {
    let mut f = Fixture::new();
    fs::write(&f.wallet.view.key, b"test secret").unwrap();
    fs::set_permissions(&f.wallet.view.key, fs::Permissions::from_mode(0o600)).unwrap();
    let target = f._tmp.path().join("backup.key");
    f.wallet.backup(&target).unwrap();
    assert_eq!(
        fs::metadata(&target).unwrap().permissions().mode() & 0o777,
        0o600
    );
    assert!(f.wallet.backup(&target).is_err());
    f.wallet.view.watch = true;
    f.state.lock().unwrap().calls.clear();
    assert!(f.wallet.backup(&target).is_err());
    assert!(
        f.wallet
            .open(target.clone(), "x".into(), String::new(), false)
            .is_err()
    );
    assert!(f.wallet.review(&"bb".repeat(32), "1", "0").is_err());
    assert!(f.state.lock().unwrap().calls.is_empty());
}
#[test]
fn explorer_remote_plaintext_credentials_and_invalid_amounts_refused() {
    for base in [
        "http://example.test",
        "https://user:secret@example.test",
        "https://example.test?q=1",
        "ftp://example.test",
    ] {
        assert!(model::explorer_json(base, "/api/stats").is_err());
    }
    let mut f = Fixture::new();
    let tx = f.sent();
    let (stats, mut data) = f.history(&tx, "applied");
    data["txs"][0]["amount"] = json!(1.5);
    assert!(f.wallet.reconcile(&stats, &data).is_err());
}
#[test]
fn contact_and_legacy_receipt_roundtrip() {
    let mut f = Fixture::new();
    f.wallet.contact("Mini", &"bb".repeat(32)).unwrap();
    let r = f.wallet.review("Mini", "1", "0").unwrap();
    assert_eq!(r["to"], "bb".repeat(32));
    f.wallet.send(&r).unwrap();
    let directory = f.wallet.store.directory.clone();
    drop(std::mem::replace(&mut f.wallet.store, Store::memory()));
    f.wallet.store = Store::open(directory).unwrap();
    assert_eq!(f.wallet.snapshot().receipts.len(), 1);
    assert_eq!(f.wallet.store.data["version"], 1);
    assert_eq!(
        f.wallet.store.data["receipts"][0]["amount"],
        COIN.to_string()
    );
}
#[test]
fn terminal_layouts_and_confirmation_gate() {
    use crossterm::event::{KeyCode, KeyEvent, KeyModifiers};
    use ratatui::{Terminal, backend::TestBackend, layout::Rect};
    let mut w = ui::demo_wallet();
    let mut u = ui::Ui::new(w.snapshot());
    for (width, height) in [(78, 24), (80, 24), (100, 30), (140, 40), (40, 12)] {
        let mut terminal = Terminal::new(TestBackend::new(width, height)).unwrap();
        for tab in 0..4 {
            u.tab = tab;
            terminal.draw(|f| u.draw(f)).unwrap();
        }
    }
    let enter = KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE);
    let esc = KeyEvent::new(KeyCode::Esc, KeyModifiers::NONE);
    u.tab = 1;
    assert!(u.key(enter, Rect::new(0, 0, 80, 24)).unwrap().is_none());
    assert!(u.form.is_none());
    // Use a spendable snapshot to exercise the actual confirmation form.
    let mut f = Fixture::new();
    let review = f.review();
    u.view = f.wallet.snapshot();
    u.review = Some(review.clone());
    u.test_confirm("");
    assert!(u.key(enter, Rect::new(0, 0, 80, 24)).unwrap().is_none());
    u.test_confirm("SEND");
    assert!(u.key(enter, Rect::new(0, 0, 40, 12)).unwrap().is_none());
    let mut terminal = Terminal::new(TestBackend::new(78, 24)).unwrap();
    terminal.draw(|f| u.draw(f)).unwrap();
    let b = terminal.backend().buffer();
    let screen = (0..24)
        .map(|y| (0..78).map(|x| b[(x, y)].symbol()).collect::<String>())
        .collect::<Vec<_>>()
        .join("\n");
    for s in [
        "Total:",
        "Sign and send",
        &"aa".repeat(32),
        &crate::payment_address::display(&"bb".repeat(32)),
        CHAIN,
    ] {
        assert!(screen.contains(s), "missing {s}: {screen}");
    }
    assert!(matches!(
        u.key(enter, Rect::new(0, 0, 80, 24)).unwrap(),
        Some(ui::Action::Send(_))
    ));
    u.test_confirm("SEND");
    assert!(u.key(esc, Rect::new(0, 0, 80, 24)).unwrap().is_none());
    assert!(u.form.is_none());
    assert!(u.review.is_none());
}

// Run explicitly with `--ignored`: disposable authenticated loopback peer, no live funds.
#[test]
#[ignore = "requires loopback networking and compiled C protocol fixtures"]
fn real_core_lost_ack_recovery_through_rust_model() {
    use std::{
        net::TcpListener,
        process::{Command, Stdio},
        thread,
        time::Duration,
    };
    struct Child(std::process::Child);
    impl Drop for Child {
        fn drop(&mut self) {
            let _ = self.0.kill();
            let _ = self.0.wait();
        }
    }
    let root = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .parent()
        .unwrap()
        .to_owned();
    let core = Backend::new(Some(
        std::env::var_os("CONSTELLA_WALLET_TEST_CORE")
            .map(PathBuf::from)
            .unwrap_or_else(|| root.join("constella-wallet-core")),
    ))
    .unwrap();
    let tmp = tempfile::tempdir().unwrap();
    let key = tmp.path().join("wallet.key");
    let addr = core.call(&["new", key.to_str().unwrap()]).unwrap()["address"]
        .as_str()
        .unwrap()
        .to_owned();
    let sock = TcpListener::bind("127.0.0.1:0").unwrap();
    let port = sock.local_addr().unwrap().port();
    drop(sock);
    let mut peer = Child(
        Command::new(
            std::env::var_os("CONSTELLA_WALLET_TEST_PEER")
                .map(PathBuf::from)
                .unwrap_or_else(|| root.join("wallet/tests/peer-test")),
        )
        .arg(port.to_string())
        .arg("drop")
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .spawn()
        .unwrap(),
    );
    let node = format!("localhost:{port}");
    let mut ready = false;
    for _ in 0..100 {
        if core.call(&["balance", &node, &addr]).is_ok() {
            ready = true;
            break;
        }
        assert!(peer.0.try_wait().unwrap().is_none());
        thread::sleep(Duration::from_millis(20));
    }
    assert!(ready);
    let directory = tmp.path().join("state");
    let mut wallet = Wallet::new(
        Box::new(core),
        Store::open(directory.clone()).unwrap(),
        key.clone(),
        node.clone(),
        String::new(),
        false,
    );
    wallet.open(key, node, String::new(), false).unwrap();
    let review = wallet.review(&"bb".repeat(32), "1", "0.001").unwrap();
    let tx = wallet.send(&review).unwrap();
    assert_eq!(tx["status"], "unknown");
    // Blank-device restore preserves the actual key and exact signed receipt.
    let backup = tmp.path().join("offline-wallet.key");
    wallet.backup(&backup).unwrap();
    let restored = tmp.path().join("blank-device");
    crate::store::private_dir(&restored).unwrap();
    fs::copy(directory.join("state.json"), restored.join("state.json")).unwrap();
    let restored_key = restored.join("wallet.key");
    fs::copy(backup, &restored_key).unwrap();
    drop(std::mem::replace(&mut wallet.store, Store::memory()));
    wallet.store = Store::open(restored).unwrap();
    wallet
        .open(restored_key, wallet.view.peer.clone(), String::new(), false)
        .unwrap();
    assert_eq!(wallet.view.address, addr);
    assert!(wallet.review(&"bb".repeat(32), "1", "0.001").is_err());
    let retry = wallet.retry(model::text(&tx, "id")).unwrap();
    assert_eq!(retry["status"], "duplicate");
    assert_eq!(retry["raw"], tx["raw"]);
    assert_eq!(wallet.snapshot().receipts.len(), 1);
}

#[test]
fn fresh_peer_rollback_blocks_review_without_explorer() {
    let mut f = Fixture::new();
    f.sent();
    f.wallet.store.data["receipts"][0]["status"] = json!("applied");
    f.wallet.store.save().unwrap();
    assert!(f.wallet.review(&"bb".repeat(32), "1", "0.001").is_err());
    assert_eq!(f.wallet.snapshot().receipts[0]["status"], "unverified");
    let disk: Value =
        serde_json::from_slice(&fs::read(f.wallet.store.directory.join("state.json")).unwrap())
            .unwrap();
    assert_eq!(disk["receipts"][0]["status"], "unverified");
}

#[test]
fn missing_wallet_explains_create_without_accessing_core() {
    let mut f = Fixture::new();
    let err = f
        .wallet
        .open(
            f.wallet.view.key.clone(),
            "localhost:18473".into(),
            String::new(),
            false,
        )
        .unwrap_err();
    assert!(err.to_string().contains("Esc, then N"));
    assert!(f.state.lock().unwrap().calls.is_empty());
    assert!(!f.wallet.view.key.exists());
}

#[test]
fn first_run_does_not_claim_node_is_offline() {
    use ratatui::{Terminal, backend::TestBackend};
    let mut f = Fixture::new();
    f.wallet.view.address.clear();
    let ui = ui::Ui::new(f.wallet.snapshot());
    let mut terminal = Terminal::new(TestBackend::new(80, 24)).unwrap();
    terminal.draw(|frame| ui.draw(frame)).unwrap();
    let buffer = terminal.backend().buffer();
    let screen = (0..24)
        .map(|y| (0..80).map(|x| buffer[(x, y)].symbol()).collect::<String>())
        .collect::<Vec<_>>()
        .join("\n");
    assert!(screen.contains("No wallet open"));
    assert!(!screen.contains("node offline"));
    assert!(screen.contains("Create a new wallet"));
}

#[test]
fn mining_all_uses_fresh_balance_and_cannot_send_to_itself() {
    let mut f = Fixture::new();
    f.wallet.view.mining = true;
    let r = f.wallet.review(&"bb".repeat(32), "ALL", "0.001").unwrap();
    assert_eq!(r["amount"], 999900000u64);
    assert_eq!(r["fee"], 100000u64);
    assert_eq!(f.wallet.send(&r).unwrap()["amount"], "999900000");
    let mut f = Fixture::new();
    f.wallet.view.mining = true;
    assert!(f.wallet.review(&"aa".repeat(32), "1", "0.001").is_err());
    assert!(
        f.wallet
            .backup(&f._tmp.path().join("forbidden.key"))
            .is_err()
    );
    assert!(
        f.wallet
            .open(
                f.wallet.view.key.clone(),
                "other:1".into(),
                String::new(),
                true
            )
            .is_err()
    );
    assert!(!f.wallet.view.key.exists());
}
#[test]
fn mining_transfer_prefills_personal_address_and_still_requires_confirmation() {
    use crossterm::event::{KeyCode, KeyEvent, KeyModifiers};
    use ratatui::{Terminal, backend::TestBackend, layout::Rect};
    let mut f = Fixture::new();
    f.wallet.view.mining = true;
    f.wallet.view.personal_address = "bb".repeat(32);
    let mut ui = ui::Ui::new(f.wallet.snapshot());
    let size = Rect::new(0, 0, 80, 24);
    let key = |k| KeyEvent::new(k, KeyModifiers::NONE);
    assert!(ui.key(key(KeyCode::Char('T')), size).unwrap().is_none());
    let mut terminal = Terminal::new(TestBackend::new(80, 24)).unwrap();
    terminal.draw(|frame| ui.draw(frame)).unwrap();
    let screen = (0..24)
        .map(|y| {
            (0..80)
                .map(|x| terminal.backend().buffer()[(x, y)].symbol())
                .collect::<String>()
        })
        .collect::<Vec<_>>()
        .join("\n");
    assert!(screen.contains("Transfer mining rewards"));
    assert!(screen.contains(&crate::payment_address::display(&"bb".repeat(32))));
    ui.key(key(KeyCode::Tab), size).unwrap();
    ui.key(key(KeyCode::Char('1')), size).unwrap();
    ui.key(key(KeyCode::Tab), size).unwrap();
    ui.key(key(KeyCode::Tab), size).unwrap();
    assert!(
        matches!(ui.key(key(KeyCode::Enter),size).unwrap(),Some(ui::Action::Review(to,amount,_)) if to==crate::payment_address::display(&"bb".repeat(32)) && amount=="1")
    );
    ui.review = Some(f.review());
    ui.test_confirm("");
    assert!(ui.key(key(KeyCode::Enter), size).unwrap().is_none());
    ui.test_confirm("SEND");
    assert!(ui.key(key(KeyCode::Esc), size).unwrap().is_none());
    assert!(
        f.state
            .lock()
            .unwrap()
            .calls
            .iter()
            .all(|c| c[0] != "prepare")
    );
}
#[test]
fn mining_receipt_migration_keeps_pending_transactions_and_locking() {
    let mut f = Fixture::new();
    f.sent();
    let personal = f.wallet.store.data.clone();
    let directory = f._tmp.path().join("mining-state");
    let mut mining = Store::open(directory.clone()).unwrap();
    mining.import_mining(&personal, &"aa".repeat(32)).unwrap();
    assert_eq!(mining.data["receipts"], personal["receipts"]);
    mining.import_mining(&personal, &"aa".repeat(32)).unwrap();
    assert_eq!(mining.data["receipts"].as_array().unwrap().len(), 1);
    assert!(mining.import_mining(&personal, &"bb".repeat(32)).is_err());
    assert!(Store::open(directory).is_err());
    assert_eq!(f.wallet.store.data, personal);
}

#[test]
fn selected_network_has_separate_keys_receipts_and_labels() {
    use model::{DEFAULT_EXPLORER, DEFAULT_PEER, KEY_PATH, MINING_STATE_PATH, NETWORK, STATE_PATH};
    assert!(KEY_PATH.contains(if cfg!(feature = "mainnet") {
        "mainnet"
    } else {
        "testnet"
    }));
    assert!(MINING_STATE_PATH.contains("mining"));
    assert_ne!(STATE_PATH, MINING_STATE_PATH);
    for chain in [
        "2094b0868a27b032",
        "743c9132822e62ea",
        "e46fea4617869975",
        "c3a06d881699acdf",
    ] {
        let mut state = Store::memory().data;
        state["chain_id"] = json!(chain);
        assert_eq!(Store::validate(&state).is_ok(), chain == CHAIN);
    }
    if cfg!(feature = "mainnet") {
        assert_eq!(CHAIN, "c3a06d881699acdf");
        assert_eq!(NETWORK, "mainnet-v5");
        assert!(STATE_PATH.contains("mainnet"));
        assert!(MINING_STATE_PATH.contains("mainnet"));
        assert!(DEFAULT_PEER.is_empty());
        assert!(DEFAULT_EXPLORER.is_empty());
    }
}

#[cfg(feature = "mainnet")]
#[test]
fn mainnet_ui_requires_checksummed_recipient_before_account_or_signing_access() {
    let mut f = Fixture::new();
    let raw = "bb".repeat(32);
    assert!(
        ui::perform(
            &mut f.wallet,
            ui::Action::Review(raw.clone(), "1".into(), "0.001".into())
        )
        .is_err()
    );
    assert!(f.state.lock().unwrap().calls.is_empty());
    let encoded = crate::payment_address::encode(&raw).unwrap();
    let review = ui::perform(
        &mut f.wallet,
        ui::Action::Review(encoded.clone(), "1".into(), "0.001".into()),
    )
    .unwrap()
    .unwrap();
    assert_eq!(review["to"], raw);
    ui::perform(&mut f.wallet, ui::Action::Contact("Alice".into(), encoded)).unwrap();
    assert_eq!(f.wallet.store.data["contacts"]["Alice"], raw);
    assert!(
        ui::perform(
            &mut f.wallet,
            ui::Action::Review("Alice".into(), "1".into(), "0.001".into())
        )
        .is_ok()
    );
    assert!(
        f.state
            .lock()
            .unwrap()
            .calls
            .iter()
            .all(|c| c[0] != "prepare" && c[0] != "broadcast")
    );
}

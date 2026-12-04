//! Mainnet UI addresses wrap the unchanged 32-byte consensus public key.
//! Generic Bech32m, HRP cst, byte version 1 followed by 32 public-key bytes.
//! These are not Bitcoin witness addresses. Testnet UI retains its legacy format.
use anyhow::Result;
#[cfg(feature = "mainnet")]
use anyhow::{Context, ensure};

pub fn display(raw: &str) -> String {
    #[cfg(feature = "mainnet")]
    {
        encode(raw).unwrap_or_else(|_| raw.into())
    }
    #[cfg(not(feature = "mainnet"))]
    {
        raw.into()
    }
}

pub fn recipient(input: &str) -> Result<String> {
    #[cfg(feature = "mainnet")]
    {
        decode(input)
    }
    #[cfg(not(feature = "mainnet"))]
    {
        crate::model::address(input)
    }
}

#[cfg(feature = "mainnet")]
pub fn encode(raw: &str) -> Result<String> {
    let raw = crate::model::address(raw)?;
    let mut bytes = vec![1u8];
    for offset in (0..64).step_by(2) {
        bytes.push(u8::from_str_radix(&raw[offset..offset + 2], 16)?);
    }
    Ok(bech32::encode::<bech32::Bech32m>(
        bech32::Hrp::parse("cst")?,
        &bytes,
    )?)
}

#[cfg(feature = "mainnet")]
pub fn decode(input: &str) -> Result<String> {
    use bech32::{Bech32m, primitives::decode::CheckedHrpstring};
    ensure!(input.len() <= 90, "Address is too long");
    let parsed = CheckedHrpstring::new::<Bech32m>(input)
        .context("Use the recipient's checksummed cst address from Receive")?;
    ensure!(
        parsed.hrp() == bech32::Hrp::parse("cst")?,
        "Address belongs to a different network"
    );
    let bytes: Vec<u8> = parsed.byte_iter().collect();
    ensure!(
        bytes.len() == 33 && bytes[0] == 1,
        "Unsupported address version or public-key length"
    );
    let raw: String = bytes[1..].iter().map(|b| format!("{b:02x}")).collect();
    ensure!(
        encode(&raw)? == input,
        "Use the canonical lowercase address without padding changes"
    );
    Ok(raw)
}

#[cfg(all(test, feature = "mainnet"))]
mod tests {
    use super::*;
    #[test]
    fn roundtrip_typo_network_version_and_checksum_policy() {
        let raw = "ab".repeat(32);
        let good = encode(&raw).unwrap();
        assert_eq!(decode(&good).unwrap(), raw);
        assert!(decode(&raw).is_err());
        assert!(decode(&good.to_uppercase()).is_err());
        for i in 0..good.len() {
            let mut changed = good.clone().into_bytes();
            changed[i] = if changed[i] == b'q' { b'p' } else { b'q' };
            assert!(decode(std::str::from_utf8(&changed).unwrap()).is_err());
        }
        for (hrp, version, size) in [("tcst", 1, 32), ("cst", 2, 32), ("cst", 1, 31)] {
            let mut bytes = vec![version];
            bytes.extend(vec![0xab; size]);
            let value = bech32::encode::<bech32::Bech32m>(bech32::Hrp::parse(hrp).unwrap(), &bytes)
                .unwrap();
            assert!(decode(&value).is_err());
        }
        let mut bytes = vec![1];
        bytes.extend([0xab; 32]);
        let old =
            bech32::encode::<bech32::Bech32>(bech32::Hrp::parse("cst").unwrap(), &bytes).unwrap();
        assert!(decode(&old).is_err());
        assert!(decode(&(good + "q")).is_err());
    }
}

use std::env;
use std::path::PathBuf;
use std::process::Command;

fn main() {
    println!("cargo:rerun-if-changed=build.rs");
    println!("cargo:rerun-if-changed=csrc/abi_probe.c");
    println!("cargo:rerun-if-env-changed=SRT_PREFIX");
    println!("cargo:rerun-if-env-changed=PKG_CONFIG_PATH");

    let mut include_dirs: Vec<String> = Vec::new();
    let mut lib_dirs: Vec<String> = Vec::new();

    if let Ok(prefix) = env::var("SRT_PREFIX") {
        include_dirs.push(format!("{prefix}/include"));
        lib_dirs.push(format!("{prefix}/lib"));
    } else if let Some((incs, libs)) = query_pkg_config() {
        include_dirs.extend(incs);
        lib_dirs.extend(libs);
    }

    if include_dirs.is_empty() {
        include_dirs.push("/usr/local/include".to_string());
        include_dirs.push("/usr/include".to_string());
    }
    if lib_dirs.is_empty() {
        lib_dirs.push("/usr/local/lib".to_string());
    }

    for dir in &lib_dirs {
        println!("cargo:rustc-link-search=native={dir}");
        if dir != "/usr/lib" && dir != "/usr/lib/x86_64-linux-gnu" {
            println!("cargo:rustc-link-arg=-Wl,-rpath,{dir}");
        }
    }
    println!("cargo:rustc-link-lib=srt");

    // Compile csrc/abi_probe.c against the exact installed <srt/srt.h> so `cargo test`
    // mathematically verifies our Rust #[repr(C)] struct sizes and field offsets.
    let out_dir = PathBuf::from(env::var("OUT_DIR").expect("OUT_DIR not set"));
    let obj_path = out_dir.join("abi_probe.o");
    let lib_path = out_dir.join("libabi_probe.a");

    let cc = env::var("CC").unwrap_or_else(|_| "cc".to_string());
    let mut cmd = Command::new(&cc);
    cmd.arg("-c").arg("-O2").arg("-fPIC").arg("csrc/abi_probe.c");
    for inc in &include_dirs {
        cmd.arg(format!("-I{inc}"));
    }
    cmd.arg("-o").arg(&obj_path);
    let status = cmd
        .status()
        .unwrap_or_else(|e| panic!("failed to invoke C compiler `{cc}`: {e}"));
    assert!(status.success(), "failed to compile csrc/abi_probe.c");

    let ar = env::var("AR").unwrap_or_else(|_| "ar".to_string());
    let ar_status = Command::new(&ar)
        .arg("rcs")
        .arg(&lib_path)
        .arg(&obj_path)
        .status()
        .unwrap_or_else(|e| panic!("failed to invoke archiver `{ar}`: {e}"));
    assert!(ar_status.success(), "failed to archive libabi_probe.a");

    println!("cargo:rustc-link-search=native={}", out_dir.display());
    println!("cargo:rustc-link-lib=static=abi_probe");
}

fn query_pkg_config() -> Option<(Vec<String>, Vec<String>)> {
    let cflags = Command::new("pkg-config")
        .args(["--cflags", "srt"])
        .output()
        .ok()?;
    if !cflags.status.success() {
        return None;
    }
    let libs = Command::new("pkg-config")
        .args(["--libs", "srt"])
        .output()
        .ok()?;
    if !libs.status.success() {
        return None;
    }
    let mut incs = Vec::new();
    for tok in String::from_utf8_lossy(&cflags.stdout).split_whitespace() {
        if let Some(dir) = tok.strip_prefix("-I") {
            if !dir.is_empty() {
                incs.push(dir.to_string());
            }
        }
    }
    let mut ldirs = Vec::new();
    for tok in String::from_utf8_lossy(&libs.stdout).split_whitespace() {
        if let Some(dir) = tok.strip_prefix("-L") {
            if !dir.is_empty() {
                ldirs.push(dir.to_string());
            }
        }
    }
    Some((incs, ldirs))
}

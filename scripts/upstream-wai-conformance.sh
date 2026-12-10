#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
POSTGREST_SOURCE_DIR="${POSTGREST_SOURCE_DIR:-${ROOT}/../postgrest}"
WORKDIR="${WORKDIR:-${ROOT}/tmp/upstream-wai-proxy}"
SHARED_REST_BASE_URL="${SHARED_REST_BASE_URL:-}"
PG_VERSION_NUM="${PG_VERSION_NUM:-150000}"
PG_VERSION_NAME="${PG_VERSION_NAME:-15.0}"
SCOPE="${UPSTREAM_WAI_SCOPE:-query-rpc}"
RUNNER="${UPSTREAM_WAI_RUNNER:-auto}"
HASKELL_DOCKER_IMAGE="${HASKELL_DOCKER_IMAGE:-haskell:9.10}"
HASKELL_DOCKER_PREPARED_IMAGE="${HASKELL_DOCKER_PREPARED_IMAGE:-shared-rest-upstream-wai-haskell:9.10}"
HASKELL_DOCKER_PREPARE_DEPS="${HASKELL_DOCKER_PREPARE_DEPS:-true}"
GENERATE_ONLY=false
BUILD_ONLY=false
KEEP_WORKDIR="${UPSTREAM_WAI_KEEP_WORKDIR:-false}"
HSPEC_ARGS=()

usage() {
  cat <<'EOF'
usage:
  scripts/upstream-wai-conformance.sh [--generate-only] [--build-only] [--keep-workdir] [--scope query-rpc|full] [--docker|--no-docker] [-- HSpec args]

Environment:
  POSTGREST_SOURCE_DIR     Upstream postgrest source checkout.
  SHARED_REST_BASE_URL     Base URL for the shared-rest instance, for example:
                           http://127.0.0.1:3000/p/demo/rest/v1
  WORKDIR                  Generated Cabal project directory.
  PG_VERSION_NUM           PgVersion number passed to RpcSpec. Default: 150000.
  PG_VERSION_NAME          PgVersion name/fullName. Default: 15.0.
  UPSTREAM_WAI_SCOPE        query-rpc (default) or full.
  UPSTREAM_WAI_RUNNER       auto (default), local, or docker.
  HASKELL_DOCKER_IMAGE      Docker image used when --docker is selected.
  HASKELL_DOCKER_PREPARE_DEPS
                           true by default; builds a local derived Haskell image
                           with libpq-dev, pkg-config, and zlib headers.
  HASKELL_DOCKER_PREPARED_IMAGE
                           Local derived image tag.
  UPSTREAM_WAI_KEEP_WORKDIR
                           false by default. Set true, or pass --keep-workdir,
                           to preserve WORKDIR/dist-newstyle between runs while
                           still regenerating Main.hs and Cabal metadata.
  UPSTREAM_WAI_PARALLEL     true to let generated HSpec groups run in parallel.
                           Default false, because upstream specs mutate shared
                           fixtures and parallel proxy execution can create
                           false failures.

Full scope accepts optional per-config service URLs. If a profile URL is unset,
it falls back to SHARED_REST_BASE_URL and the corresponding tests will expose
configuration drift:

  SHARED_REST_BASE_URL_MAX_ROWS
  SHARED_REST_BASE_URL_UNICODE
  SHARED_REST_BASE_URL_OPENAPI_DISABLED
  SHARED_REST_BASE_URL_OPENAPI_IGNORE_PRIV
  SHARED_REST_BASE_URL_OPENAPI_PROXY
  SHARED_REST_BASE_URL_OPENAPI_SECURITY
  SHARED_REST_BASE_URL_NO_ANON
  SHARED_REST_BASE_URL_NO_JWT_SECRET
  SHARED_REST_BASE_URL_BINARY_JWT
  SHARED_REST_BASE_URL_AUDIENCE_JWT
  SHARED_REST_BASE_URL_ASYMMETRIC_JWK
  SHARED_REST_BASE_URL_ASYMMETRIC_JWK_SET
  SHARED_REST_BASE_URL_EXTRA_SEARCH_PATH
  SHARED_REST_BASE_URL_ROOT_SPEC
  SHARED_REST_BASE_URL_RESPONSE_HEADERS
  SHARED_REST_BASE_URL_MULTIPLE_SCHEMA
  SHARED_REST_BASE_URL_PLAN_ENABLED
  SHARED_REST_BASE_URL_OBSERVABILITY
  SHARED_REST_BASE_URL_SERVER_TIMING
  SHARED_REST_BASE_URL_AGGREGATES_ENABLED
  SHARED_REST_BASE_URL_TIMEZONE_DISABLED
  SHARED_REST_BASE_URL_TX_DISALLOW_ROLLBACK
  SHARED_REST_BASE_URL_TX_FORCE_ROLLBACK
  SHARED_REST_BASE_URL_PG_SAFEUPDATE

This generates a Haskell/WAI proxy runner that executes the upstream QuerySpec
and RpcSpec modules, or the full upstream Feature suite, through hspec-wai
against running shared-rest HTTP servers.
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --generate-only)
      GENERATE_ONLY=true
      shift
      ;;
    --build-only)
      BUILD_ONLY=true
      shift
      ;;
    --keep-workdir)
      KEEP_WORKDIR=true
      shift
      ;;
    --scope)
      SCOPE="${2:-}"
      shift 2
      ;;
    --scope=*)
      SCOPE="${1#*=}"
      shift
      ;;
    --docker)
      RUNNER="docker"
      shift
      ;;
    --no-docker)
      RUNNER="local"
      shift
      ;;
    --)
      shift
      HSPEC_ARGS+=("$@")
      break
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [[ ! -d "${POSTGREST_SOURCE_DIR}/test/spec/Feature" ]]; then
  echo "missing PostgREST spec directory: ${POSTGREST_SOURCE_DIR}/test/spec/Feature" >&2
  exit 1
fi

case "${SCOPE}" in
  query-rpc|full) ;;
  *)
    echo "unsupported upstream WAI scope: ${SCOPE}" >&2
    usage >&2
    exit 2
    ;;
esac

case "${RUNNER}" in
  auto|local|docker) ;;
  *)
    echo "unsupported upstream WAI runner: ${RUNNER}" >&2
    usage >&2
    exit 2
    ;;
esac

if [[ "${KEEP_WORKDIR}" =~ ^(1|true|yes|on)$ ]]; then
  mkdir -p "${WORKDIR}/test/spec"
  rm -rf "${WORKDIR}/upstream-spec" "${WORKDIR}/test/spec/fixtures"
else
  rm -rf "${WORKDIR}"
  mkdir -p "${WORKDIR}/test/spec"
fi
ln -s "${POSTGREST_SOURCE_DIR}/test/spec" "${WORKDIR}/upstream-spec"
ln -s "${POSTGREST_SOURCE_DIR}/test/spec/fixtures" "${WORKDIR}/test/spec/fixtures"

if [[ "${SCOPE}" == "query-rpc" ]]; then
  OTHER_MODULES=$(cat <<'EOF'
                    Feature.Query.QuerySpec
                    Feature.Query.RpcSpec
                    SpecHelper
EOF
)
  MODULE_IMPORTS=$(cat <<'EOF'
import qualified Feature.Query.QuerySpec
import qualified Feature.Query.RpcSpec
EOF
)
  SPEC_CALLS=$(cat <<'EOF'
    parallel $ runSpec manager defaultBase "Feature.Query.QuerySpec" Feature.Query.QuerySpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.RpcSpec" (Feature.Query.RpcSpec.spec pgVersion)
EOF
)
else
  OTHER_MODULES=$(cat <<'EOF'
                    Feature.Auth.AsymmetricJwtSpec
                    Feature.Auth.AudienceJwtSecretSpec
                    Feature.Auth.AuthSpec
                    Feature.Auth.BinaryJwtSecretSpec
                    Feature.Auth.NoAnonSpec
                    Feature.Auth.NoJwtSecretSpec
                    Feature.ConcurrentSpec
                    Feature.CorsSpec
                    Feature.ExtraSearchPathSpec
                    Feature.NoSuperuserSpec
                    Feature.ObservabilitySpec
                    Feature.OpenApi.DisabledOpenApiSpec
                    Feature.OpenApi.IgnorePrivOpenApiSpec
                    Feature.OpenApi.OpenApiSpec
                    Feature.OpenApi.ProxySpec
                    Feature.OpenApi.RootSpec
                    Feature.OpenApi.SecurityOpenApiSpec
                    Feature.OptionsSpec
                    Feature.Query.AggregateFunctionsSpec
                    Feature.Query.AndOrParamsSpec
                    Feature.Query.ComputedRelsSpec
                    Feature.Query.CustomMediaSpec
                    Feature.Query.DeleteSpec
                    Feature.Query.EmbedDisambiguationSpec
                    Feature.Query.EmbedInnerJoinSpec
                    Feature.Query.ErrorSpec
                    Feature.Query.InsertSpec
                    Feature.Query.JsonOperatorSpec
                    Feature.Query.MultipleSchemaSpec
                    Feature.Query.NullsStripSpec
                    Feature.Query.PgSafeUpdateSpec
                    Feature.Query.PlanSpec
                    Feature.Query.PostGISSpec
                    Feature.Query.Preferences.HandlingSpec
                    Feature.Query.Preferences.MaxAffectedSpec
                    Feature.Query.Preferences.TimezoneSpec
                    Feature.Query.QueryLimitedSpec
                    Feature.Query.QuerySpec
                    Feature.Query.RangeSpec
                    Feature.Query.RawOutputTypesSpec
                    Feature.Query.RelatedQueriesSpec
                    Feature.Query.RpcSpec
                    Feature.Query.ServerTimingSpec
                    Feature.Query.SingularSpec
                    Feature.Query.SpreadQueriesSpec
                    Feature.Query.UnicodeSpec
                    Feature.Query.UpdateSpec
                    Feature.Query.UpsertSpec
                    Feature.RollbackSpec
                    Feature.RpcPreRequestGucsSpec
                    SpecHelper
EOF
)
  MODULE_IMPORTS=$(cat <<'EOF'
import qualified Feature.Auth.AsymmetricJwtSpec
import qualified Feature.Auth.AudienceJwtSecretSpec
import qualified Feature.Auth.AuthSpec
import qualified Feature.Auth.BinaryJwtSecretSpec
import qualified Feature.Auth.NoAnonSpec
import qualified Feature.Auth.NoJwtSecretSpec
import qualified Feature.ConcurrentSpec
import qualified Feature.CorsSpec
import qualified Feature.ExtraSearchPathSpec
import qualified Feature.NoSuperuserSpec
import qualified Feature.ObservabilitySpec
import qualified Feature.OpenApi.DisabledOpenApiSpec
import qualified Feature.OpenApi.IgnorePrivOpenApiSpec
import qualified Feature.OpenApi.OpenApiSpec
import qualified Feature.OpenApi.ProxySpec
import qualified Feature.OpenApi.RootSpec
import qualified Feature.OpenApi.SecurityOpenApiSpec
import qualified Feature.OptionsSpec
import qualified Feature.Query.AggregateFunctionsSpec
import qualified Feature.Query.AndOrParamsSpec
import qualified Feature.Query.ComputedRelsSpec
import qualified Feature.Query.CustomMediaSpec
import qualified Feature.Query.DeleteSpec
import qualified Feature.Query.EmbedDisambiguationSpec
import qualified Feature.Query.EmbedInnerJoinSpec
import qualified Feature.Query.ErrorSpec
import qualified Feature.Query.InsertSpec
import qualified Feature.Query.JsonOperatorSpec
import qualified Feature.Query.MultipleSchemaSpec
import qualified Feature.Query.NullsStripSpec
import qualified Feature.Query.PgSafeUpdateSpec
import qualified Feature.Query.PlanSpec
import qualified Feature.Query.PostGISSpec
import qualified Feature.Query.Preferences.HandlingSpec
import qualified Feature.Query.Preferences.MaxAffectedSpec
import qualified Feature.Query.Preferences.TimezoneSpec
import qualified Feature.Query.QueryLimitedSpec
import qualified Feature.Query.QuerySpec
import qualified Feature.Query.RangeSpec
import qualified Feature.Query.RawOutputTypesSpec
import qualified Feature.Query.RelatedQueriesSpec
import qualified Feature.Query.RpcSpec
import qualified Feature.Query.ServerTimingSpec
import qualified Feature.Query.SingularSpec
import qualified Feature.Query.SpreadQueriesSpec
import qualified Feature.Query.UnicodeSpec
import qualified Feature.Query.UpdateSpec
import qualified Feature.Query.UpsertSpec
import qualified Feature.RollbackSpec
import qualified Feature.RpcPreRequestGucsSpec
EOF
)
  SPEC_CALLS=$(cat <<'EOF'
    parallel $ runSpec manager defaultBase "Feature.Auth.AudienceJwtSecretSpec.disabledSpec" Feature.Auth.AudienceJwtSecretSpec.disabledSpec
    parallel $ runSpec manager defaultBase "Feature.Auth.AuthSpec" Feature.Auth.AuthSpec.spec
    parallel $ runSpec manager defaultBase "Feature.ConcurrentSpec" Feature.ConcurrentSpec.spec
    parallel $ runSpec manager defaultBase "Feature.CorsSpec" Feature.CorsSpec.spec
    parallel $ runSpec manager defaultBase "Feature.CustomMediaSpec" Feature.Query.CustomMediaSpec.spec
    parallel $ runSpec manager defaultBase "Feature.NoSuperuserSpec" Feature.NoSuperuserSpec.spec
    parallel $ runSpec manager defaultBase "Feature.OpenApi.OpenApiSpec" Feature.OpenApi.OpenApiSpec.spec
    parallel $ runSpec manager defaultBase "Feature.OptionsSpec" Feature.OptionsSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.AndOrParamsSpec" Feature.Query.AndOrParamsSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.ComputedRelsSpec" Feature.Query.ComputedRelsSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.DeleteSpec" Feature.Query.DeleteSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.EmbedDisambiguationSpec" Feature.Query.EmbedDisambiguationSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.EmbedInnerJoinSpec" Feature.Query.EmbedInnerJoinSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.InsertSpec" Feature.Query.InsertSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.JsonOperatorSpec" Feature.Query.JsonOperatorSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.NullsStripSpec" Feature.Query.NullsStripSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.PgErrorCodeMappingSpec" Feature.Query.ErrorSpec.pgErrorCodeMapping
    parallel $ runSpec manager defaultBase "Feature.Query.PgSafeUpdateSpec.disabledSpec" Feature.Query.PgSafeUpdateSpec.disabledSpec
    parallel $ runSpec manager defaultBase "Feature.Query.PlanSpec.disabledSpec" Feature.Query.PlanSpec.disabledSpec
    parallel $ runSpec manager defaultBase "Feature.Query.Preferences.HandlingSpec" Feature.Query.Preferences.HandlingSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.Preferences.MaxAffectedSpec" Feature.Query.Preferences.MaxAffectedSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.QuerySpec" Feature.Query.QuerySpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.RawOutputTypesSpec" Feature.Query.RawOutputTypesSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.RelatedQueriesSpec" Feature.Query.RelatedQueriesSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.RpcSpec" (Feature.Query.RpcSpec.spec pgVersion)
    parallel $ runSpec manager defaultBase "Feature.Query.SingularSpec" Feature.Query.SingularSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.SpreadQueriesSpec" Feature.Query.SpreadQueriesSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.UpdateSpec" Feature.Query.UpdateSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.UpsertSpec" Feature.Query.UpsertSpec.spec
    parallel $ runSpec manager defaultBase "Feature.Query.RangeSpec" Feature.Query.RangeSpec.spec
    parallel $ runSpec manager maxRowsBase "Feature.Query.QueryLimitedSpec" Feature.Query.QueryLimitedSpec.spec
    parallel $ runSpec manager unicodeBase "Feature.Query.UnicodeSpec" Feature.Query.UnicodeSpec.spec
    parallel $ runSpec manager openapiDisabledBase "Feature.DisabledOpenApiSpec" Feature.OpenApi.DisabledOpenApiSpec.spec
    parallel $ runSpec manager openapiIgnorePrivBase "Feature.OpenApi.IgnorePrivOpenApiSpec" Feature.OpenApi.IgnorePrivOpenApiSpec.spec
    parallel $ runSpec manager openapiProxyBase "Feature.OpenApi.ProxySpec" Feature.OpenApi.ProxySpec.spec
    parallel $ runSpec manager openapiSecurityBase "Feature.OpenApi.SecurityOpenApiSpec" Feature.OpenApi.SecurityOpenApiSpec.spec
    parallel $ runSpec manager noAnonBase "Feature.Auth.NoAnonSpec" Feature.Auth.NoAnonSpec.spec
    parallel $ runSpec manager noJwtSecretBase "Feature.Auth.NoJwtSecretSpec" Feature.Auth.NoJwtSecretSpec.spec
    parallel $ runSpec manager binaryJwtBase "Feature.Auth.BinaryJwtSecretSpec" Feature.Auth.BinaryJwtSecretSpec.spec
    parallel $ runSpec manager audienceJwtBase "Feature.Auth.AudienceJwtSecretSpec" Feature.Auth.AudienceJwtSecretSpec.spec
    parallel $ runSpec manager asymmetricJwkBase "Feature.Auth.AsymmetricJwtSpec.jwk" Feature.Auth.AsymmetricJwtSpec.spec
    parallel $ runSpec manager asymmetricJwkSetBase "Feature.Auth.AsymmetricJwtSpec.jwkSet" Feature.Auth.AsymmetricJwtSpec.spec
    parallel $ runSpec manager extraSearchPathBase "Feature.ExtraSearchPathSpec" Feature.ExtraSearchPathSpec.spec
    parallel $ runSpec manager extraSearchPathBase "Feature.Query.PostGISSpec" Feature.Query.PostGISSpec.spec
    parallel $ runSpec manager rootSpecBase "Feature.OpenApi.RootSpec" Feature.OpenApi.RootSpec.spec
    parallel $ runSpec manager responseHeadersBase "Feature.RpcPreRequestGucsSpec" Feature.RpcPreRequestGucsSpec.spec
    parallel $ runSpec manager multipleSchemaBase "Feature.Query.MultipleSchemaSpec" Feature.Query.MultipleSchemaSpec.spec
    parallel $ runSpec manager planEnabledBase "Feature.Query.PlanSpec" Feature.Query.PlanSpec.spec
    parallel $ runSpec manager observabilityBase "Feature.ObservabilitySpec" Feature.ObservabilitySpec.spec
    parallel $ runSpec manager serverTimingBase "Feature.Query.ServerTimingSpec" Feature.Query.ServerTimingSpec.spec
    parallel $ runSpec manager aggregatesEnabledBase "Feature.Query.AggregateFunctionsSpec.allowed" Feature.Query.AggregateFunctionsSpec.allowed
    parallel $ runSpec manager defaultBase "Feature.Query.AggregateFunctionsSpec.disallowed" Feature.Query.AggregateFunctionsSpec.disallowed
    parallel $ runSpec manager defaultBase "Feature.Query.Preferences.TimezoneSpec.enabledSpec" Feature.Query.Preferences.TimezoneSpec.enabledSpec
    parallel $ runSpec manager timezoneDisabledBase "Feature.Query.Preferences.TimezoneSpec.disabledSpec" Feature.Query.Preferences.TimezoneSpec.disabledSpec
    runSpec manager defaultBase "Feature.RollbackSpec.allowed" Feature.RollbackSpec.allowed
    runSpec manager txDisallowRollbackBase "Feature.RollbackSpec.disallowed" Feature.RollbackSpec.disallowed
    runSpec manager txForceRollbackBase "Feature.RollbackSpec.forced" Feature.RollbackSpec.forced
    runSpec manager pgSafeUpdateBase "Feature.Query.PgSafeUpdateSpec" Feature.Query.PgSafeUpdateSpec.spec
EOF
)
fi

cat > "${WORKDIR}/cabal.project" <<EOF
packages:
  .
  ${POSTGREST_SOURCE_DIR}

package postgrest
  ghc-options: -Wwarn
EOF

cat > "${WORKDIR}/shared-rest-upstream-wai.cabal" <<EOF
cabal-version:      3.0
name:               shared-rest-upstream-wai
version:            0.1.0.0
build-type:         Simple

executable shared-rest-upstream-wai
  main-is:          Main.hs
  hs-source-dirs:   .
                    upstream-spec
  default-language: Haskell2010
  default-extensions:
                    OverloadedStrings
                    QuasiQuotes
                    NoImplicitPrelude
  other-modules:${OTHER_MODULES}
  build-depends:    base              >= 4.9 && < 4.22
                  , aeson             >= 2.0.3 && < 2.3
                  , aeson-qq          >= 0.8.1 && < 0.9
                  , async             >= 2.1.1 && < 2.3
                  , base64-bytestring >= 1 && < 1.3
                  , bytestring        >= 0.10.8 && < 0.13
                  , case-insensitive  >= 1.2 && < 1.3
                  , containers        >= 0.5.7 && < 0.8
                  , heredoc           >= 0.2 && < 0.3
                  , hasql-pool        >= 1.0.1 && <= 1.3.0.4
                  , hasql-transaction >= 1.0.1 && <= 1.2.1
                  , hspec             >= 2.3 && < 2.12
                  , hspec-expectations >= 0.8.4 && < 0.9
                  , hspec-wai         >= 0.10 && < 0.12
                  , hspec-wai-json    >= 0.10 && < 0.12
                  , http-client       >= 0.7 && < 0.8
                  , http-client-tls   >= 0.3 && < 0.4
                  , http-types        >= 0.12.3 && < 0.13
                  , jose-jwt          >= 0.9.6 && < 0.11
                  , lens              >= 4.14 && < 5.4
                  , lens-aeson        >= 1.0.1 && < 1.3
                  , monad-control     >= 1.0.1 && < 1.1
                  , postgrest
                  , process           >= 1.4.2 && < 1.7
                  , prometheus-client >= 1.1.1 && < 1.2.0
                  , protolude         >= 0.3.1 && < 0.4
                  , regex-tdfa        >= 1.2.2 && < 1.4
                  , scientific        >= 0.3.4 && < 0.4
                  , text              >= 1.2.2 && < 2.2
                  , transformers-base >= 0.4.4 && < 0.5
                  , wai               >= 3.2.1 && < 3.3
                  , wai-extra         >= 3.0.19 && < 3.2
  ghc-options:      -threaded -O0 -fno-warn-missing-signatures
EOF

cat > "${WORKDIR}/Main.hs" <<EOF
module Main where

import qualified Data.ByteString.Char8 as BS
import qualified Data.CaseInsensitive  as CI
import           Data.Char (toLower)
import           Network.HTTP.Client
import           Network.HTTP.Client.TLS (tlsManagerSettings)
import           Network.HTTP.Types (RequestHeaders)
import           Network.Wai (Application)
import qualified Network.Wai as Wai
import           PostgREST.Config.PgVersion (PgVersion (..))
import           Protolude hiding (get)
import           Prelude (String)
import           System.Environment (lookupEnv)
import qualified System.Exit as Exit
import           Test.Hspec
import qualified Test.Hspec as Hspec

${MODULE_IMPORTS}

main :: IO ()
main = do
  defaultBase <- requireEnv "SHARED_REST_BASE_URL"
  pgVersionNum <- readEnvInt "PG_VERSION_NUM" 150000
  pgVersionName <- fromMaybe "15.0" <$> lookupEnv "PG_VERSION_NAME"
  parallelEnabled <- readEnvBool "UPSTREAM_WAI_PARALLEL" False
  maxRowsBase <- optionalBase "SHARED_REST_BASE_URL_MAX_ROWS" defaultBase
  unicodeBase <- optionalBase "SHARED_REST_BASE_URL_UNICODE" defaultBase
  openapiDisabledBase <- optionalBase "SHARED_REST_BASE_URL_OPENAPI_DISABLED" defaultBase
  openapiIgnorePrivBase <- optionalBase "SHARED_REST_BASE_URL_OPENAPI_IGNORE_PRIV" defaultBase
  openapiProxyBase <- optionalBase "SHARED_REST_BASE_URL_OPENAPI_PROXY" defaultBase
  openapiSecurityBase <- optionalBase "SHARED_REST_BASE_URL_OPENAPI_SECURITY" defaultBase
  noAnonBase <- optionalBase "SHARED_REST_BASE_URL_NO_ANON" defaultBase
  noJwtSecretBase <- optionalBase "SHARED_REST_BASE_URL_NO_JWT_SECRET" defaultBase
  binaryJwtBase <- optionalBase "SHARED_REST_BASE_URL_BINARY_JWT" defaultBase
  audienceJwtBase <- optionalBase "SHARED_REST_BASE_URL_AUDIENCE_JWT" defaultBase
  asymmetricJwkBase <- optionalBase "SHARED_REST_BASE_URL_ASYMMETRIC_JWK" defaultBase
  asymmetricJwkSetBase <- optionalBase "SHARED_REST_BASE_URL_ASYMMETRIC_JWK_SET" asymmetricJwkBase
  extraSearchPathBase <- optionalBase "SHARED_REST_BASE_URL_EXTRA_SEARCH_PATH" defaultBase
  rootSpecBase <- optionalBase "SHARED_REST_BASE_URL_ROOT_SPEC" defaultBase
  responseHeadersBase <- optionalBase "SHARED_REST_BASE_URL_RESPONSE_HEADERS" defaultBase
  multipleSchemaBase <- optionalBase "SHARED_REST_BASE_URL_MULTIPLE_SCHEMA" defaultBase
  planEnabledBase <- optionalBase "SHARED_REST_BASE_URL_PLAN_ENABLED" defaultBase
  observabilityBase <- optionalBase "SHARED_REST_BASE_URL_OBSERVABILITY" defaultBase
  serverTimingBase <- optionalBase "SHARED_REST_BASE_URL_SERVER_TIMING" defaultBase
  aggregatesEnabledBase <- optionalBase "SHARED_REST_BASE_URL_AGGREGATES_ENABLED" defaultBase
  timezoneDisabledBase <- optionalBase "SHARED_REST_BASE_URL_TIMEZONE_DISABLED" defaultBase
  txDisallowRollbackBase <- optionalBase "SHARED_REST_BASE_URL_TX_DISALLOW_ROLLBACK" defaultBase
  txForceRollbackBase <- optionalBase "SHARED_REST_BASE_URL_TX_FORCE_ROLLBACK" defaultBase
  pgSafeUpdateBase <- optionalBase "SHARED_REST_BASE_URL_PG_SAFEUPDATE" defaultBase
  manager <- newManager tlsManagerSettings
  let pgVersion = PgVersion (fromIntegral pgVersionNum) (toS pgVersionName) (toS pgVersionName)
      parallel = if parallelEnabled then Hspec.parallel else identity
  hspec $ do
${SPEC_CALLS}

requireEnv :: String -> IO String
requireEnv name = do
  value <- lookupEnv name
  case value of
    Just v | not (null v) -> pure v
    _ -> Exit.die $ name <> " is required"

optionalBase :: String -> String -> IO String
optionalBase name fallback = do
  value <- lookupEnv name
  case value of
    Just v | not (null v) -> pure v
    _ -> pure fallback

readEnvInt :: String -> Int -> IO Int
readEnvInt name def = do
  value <- lookupEnv name
  pure $ fromMaybe def (value >>= readMaybe)

readEnvBool :: String -> Bool -> IO Bool
readEnvBool name def = do
  value <- lookupEnv name
  pure $ case fmap (map toLower) value of
    Just "1" -> True
    Just "true" -> True
    Just "yes" -> True
    Just "on" -> True
    Just "0" -> False
    Just "false" -> False
    Just "no" -> False
    Just "off" -> False
    _ -> def

runSpec :: Manager -> String -> String -> SpecWith ((), Application) -> Spec
runSpec manager base label body =
  before (pure ((), proxyApplication manager (trimRightSlash base))) $
    describe label body

trimRightSlash :: String -> String
trimRightSlash = reverse . dropWhile (== '/') . reverse

proxyApplication :: Manager -> String -> Application
proxyApplication manager base waiReq respond = do
  body <- Wai.strictRequestBody waiReq
  upstreamReq0 <- parseRequest (base <> BS.unpack (Wai.rawPathInfo waiReq) <> BS.unpack (Wai.rawQueryString waiReq))
  let upstreamReq = upstreamReq0
        { method = Wai.requestMethod waiReq
        , requestHeaders = filterForwardHeaders (Wai.requestHeaders waiReq)
        , requestBody = RequestBodyLBS body
        , redirectCount = 0
        , responseTimeout = responseTimeoutMicro 60000000
        }
  upstreamResp <- httpLbs upstreamReq manager
  respond $ Wai.responseLBS (responseStatus upstreamResp) (responseHeaders upstreamResp) (responseBody upstreamResp)

filterForwardHeaders :: RequestHeaders -> RequestHeaders
filterForwardHeaders = filter (not . hopByHop . fst)
  where
    hopByHop name =
      name == CI.mk (BS.pack "host") ||
      name == CI.mk (BS.pack "content-length") ||
      name == CI.mk (BS.pack "connection")
EOF

echo "generated upstream WAI proxy harness in ${WORKDIR}"

if [[ "${GENERATE_ONLY}" == "true" ]]; then
  exit 0
fi

if [[ "${BUILD_ONLY}" != "true" && -z "${SHARED_REST_BASE_URL}" ]]; then
  echo "SHARED_REST_BASE_URL is required unless --generate-only is used" >&2
  exit 2
fi

run_with_local_cabal() {
  (
    cd "${WORKDIR}"
    if [[ "${BUILD_ONLY}" == "true" ]]; then
      cabal v2-build shared-rest-upstream-wai
    else
      local -a run_cmd=(cabal v2-run shared-rest-upstream-wai)
      if [[ ${#HSPEC_ARGS[@]} -gt 0 ]]; then
        run_cmd+=(-- "${HSPEC_ARGS[@]}")
      fi
      SHARED_REST_BASE_URL="${SHARED_REST_BASE_URL}" \
      PG_VERSION_NUM="${PG_VERSION_NUM}" \
      PG_VERSION_NAME="${PG_VERSION_NAME}" \
      "${run_cmd[@]}"
    fi
  )
}

run_with_docker_cabal() {
  if ! command -v docker >/dev/null 2>&1; then
    echo "docker is required for upstream WAI docker runner" >&2
    exit 2
  fi
  mkdir -p "${ROOT}/tmp/cabal-home"
  local docker_image="${HASKELL_DOCKER_IMAGE}"
  if [[ "${HASKELL_DOCKER_PREPARE_DEPS}" =~ ^(1|true|yes)$ ]]; then
    local dockerfile="${ROOT}/tmp/upstream-wai-haskell.Dockerfile"
    cat > "${dockerfile}" <<EOF_DOCKER
ARG BASE_IMAGE=${HASKELL_DOCKER_IMAGE}
FROM \${BASE_IMAGE}
RUN apt-get update \
  && apt-get install -y --no-install-recommends ca-certificates wget gnupg pkg-config zlib1g-dev \
  && echo "deb http://apt.postgresql.org/pub/repos/apt bullseye-pgdg main" > /etc/apt/sources.list.d/pgdg.list \
  && wget -qO- https://www.postgresql.org/media/keys/ACCC4CF8.asc | apt-key add - \
  && apt-get update \
  && apt-get install -y --no-install-recommends libpq-dev \
  && rm -rf /var/lib/apt/lists/*
EOF_DOCKER
    docker build -t "${HASKELL_DOCKER_PREPARED_IMAGE}" -f "${dockerfile}" "${ROOT}/tmp"
    docker_image="${HASKELL_DOCKER_PREPARED_IMAGE}"
  fi
  docker_cmd='cabal update >/dev/null && '
  if [[ "${BUILD_ONLY}" == "true" ]]; then
    docker_cmd+='cabal v2-build shared-rest-upstream-wai'
  else
    docker_cmd+='cabal v2-run shared-rest-upstream-wai'
    if [[ ${#HSPEC_ARGS[@]} -gt 0 ]]; then
      docker_cmd+=' --'
      for arg in "${HSPEC_ARGS[@]}"; do
        printf -v quoted ' %q' "${arg}"
        docker_cmd+="${quoted}"
      done
    fi
  fi
  docker run --rm --network host \
    --user "$(id -u):$(id -g)" \
    -e HOME=/tmp/cabal-home \
    -e SHARED_REST_BASE_URL="${SHARED_REST_BASE_URL}" \
    -e PG_VERSION_NUM="${PG_VERSION_NUM}" \
    -e PG_VERSION_NAME="${PG_VERSION_NAME}" \
    -e UPSTREAM_WAI_PARALLEL="${UPSTREAM_WAI_PARALLEL:-}" \
    -e SHARED_REST_BASE_URL_MAX_ROWS="${SHARED_REST_BASE_URL_MAX_ROWS:-}" \
    -e SHARED_REST_BASE_URL_UNICODE="${SHARED_REST_BASE_URL_UNICODE:-}" \
    -e SHARED_REST_BASE_URL_OPENAPI_DISABLED="${SHARED_REST_BASE_URL_OPENAPI_DISABLED:-}" \
    -e SHARED_REST_BASE_URL_OPENAPI_IGNORE_PRIV="${SHARED_REST_BASE_URL_OPENAPI_IGNORE_PRIV:-}" \
    -e SHARED_REST_BASE_URL_OPENAPI_PROXY="${SHARED_REST_BASE_URL_OPENAPI_PROXY:-}" \
    -e SHARED_REST_BASE_URL_OPENAPI_SECURITY="${SHARED_REST_BASE_URL_OPENAPI_SECURITY:-}" \
    -e SHARED_REST_BASE_URL_NO_ANON="${SHARED_REST_BASE_URL_NO_ANON:-}" \
    -e SHARED_REST_BASE_URL_NO_JWT_SECRET="${SHARED_REST_BASE_URL_NO_JWT_SECRET:-}" \
    -e SHARED_REST_BASE_URL_BINARY_JWT="${SHARED_REST_BASE_URL_BINARY_JWT:-}" \
    -e SHARED_REST_BASE_URL_AUDIENCE_JWT="${SHARED_REST_BASE_URL_AUDIENCE_JWT:-}" \
    -e SHARED_REST_BASE_URL_ASYMMETRIC_JWK="${SHARED_REST_BASE_URL_ASYMMETRIC_JWK:-}" \
    -e SHARED_REST_BASE_URL_ASYMMETRIC_JWK_SET="${SHARED_REST_BASE_URL_ASYMMETRIC_JWK_SET:-}" \
    -e SHARED_REST_BASE_URL_EXTRA_SEARCH_PATH="${SHARED_REST_BASE_URL_EXTRA_SEARCH_PATH:-}" \
    -e SHARED_REST_BASE_URL_ROOT_SPEC="${SHARED_REST_BASE_URL_ROOT_SPEC:-}" \
    -e SHARED_REST_BASE_URL_RESPONSE_HEADERS="${SHARED_REST_BASE_URL_RESPONSE_HEADERS:-}" \
    -e SHARED_REST_BASE_URL_MULTIPLE_SCHEMA="${SHARED_REST_BASE_URL_MULTIPLE_SCHEMA:-}" \
    -e SHARED_REST_BASE_URL_PLAN_ENABLED="${SHARED_REST_BASE_URL_PLAN_ENABLED:-}" \
    -e SHARED_REST_BASE_URL_OBSERVABILITY="${SHARED_REST_BASE_URL_OBSERVABILITY:-}" \
    -e SHARED_REST_BASE_URL_SERVER_TIMING="${SHARED_REST_BASE_URL_SERVER_TIMING:-}" \
    -e SHARED_REST_BASE_URL_AGGREGATES_ENABLED="${SHARED_REST_BASE_URL_AGGREGATES_ENABLED:-}" \
    -e SHARED_REST_BASE_URL_TIMEZONE_DISABLED="${SHARED_REST_BASE_URL_TIMEZONE_DISABLED:-}" \
    -e SHARED_REST_BASE_URL_TX_DISALLOW_ROLLBACK="${SHARED_REST_BASE_URL_TX_DISALLOW_ROLLBACK:-}" \
    -e SHARED_REST_BASE_URL_TX_FORCE_ROLLBACK="${SHARED_REST_BASE_URL_TX_FORCE_ROLLBACK:-}" \
    -e SHARED_REST_BASE_URL_PG_SAFEUPDATE="${SHARED_REST_BASE_URL_PG_SAFEUPDATE:-}" \
    -v "${ROOT}:${ROOT}" \
    -v "${POSTGREST_SOURCE_DIR}:${POSTGREST_SOURCE_DIR}:ro" \
    -v "${ROOT}/tmp/cabal-home:/tmp/cabal-home" \
    -w "${WORKDIR}" \
    "${docker_image}" \
    bash -c "${docker_cmd}"
}

if command -v cabal >/dev/null 2>&1 && command -v ghc >/dev/null 2>&1; then
  run_with_local_cabal
  exit $?
fi

case "${RUNNER}" in
  local)
    echo "ghc/cabal are required to run the generated upstream WAI proxy harness with --no-docker" >&2
    exit 2
    ;;
  docker|auto)
    echo "ghc/cabal not found; running upstream WAI proxy harness through Docker image ${HASKELL_DOCKER_IMAGE}" >&2
    run_with_docker_cabal
    ;;
esac

package shellcmd

import (
	"maps"
	"strings"
)

// The names a readable Python program may use. Each list holds what is known
// to write no file and run no code under any other name, so a name that is
// missing makes the program unreadable, never quiet.

func pyNames(lists ...string) map[string]bool {
	out := map[string]bool{}
	for _, list := range lists {
		for _, n := range strings.Fields(list) {
			out[n] = true
		}
	}
	return out
}

// pyReads is the API of attributes that only read or compute.
func pyReads(names string) map[string]pyAPI {
	out := map[string]pyAPI{}
	for n := range pyNames(names) {
		out[n] = pyAPI{}
	}
	return out
}

func pyWith(a, b map[string]pyAPI) map[string]pyAPI {
	out := maps.Clone(a)
	maps.Copy(out, b)
	return out
}

// pyKnown are the keywords and the builtins that a program may use freely.
// open and type are read where they are used. With them, pyBanned and pyOld,
// these are all of Python's builtins, so a name in none of them that the
// program does not bind has no value.
var pyKnown = pyNames(
	`False None True and as assert async await break class continue def del elif else except finally for from global if import in is lambda
	 nonlocal not or pass raise return try while with yield`,
	`Ellipsis NotImplemented abs aiter all anext any ascii bin bool bytearray bytes callable chr classmethod complex copyright credits dict dir divmod enumerate
	 exit filter float format frozendict frozenset hasattr hash hex id input int isinstance issubclass iter len license list map max memoryview min next object
	 oct ord pow print property quit range repr reversed round set slice sorted staticmethod str sum super tuple zip
	 __name__ __file__ __doc__`,
	`ArithmeticError AssertionError AttributeError BaseException BaseExceptionGroup BlockingIOError BrokenPipeError BufferError BytesWarning
	 ChildProcessError ConnectionAbortedError ConnectionError ConnectionRefusedError ConnectionResetError DeprecationWarning EOFError
	 EncodingWarning EnvironmentError Exception ExceptionGroup FileExistsError FileNotFoundError FloatingPointError FutureWarning GeneratorExit
	 IOError ImportError ImportWarning IndentationError IndexError InterruptedError IsADirectoryError KeyError KeyboardInterrupt LookupError
	 MemoryError ModuleNotFoundError NameError NotADirectoryError NotImplementedError OSError OverflowError PendingDeprecationWarning
	 PermissionError ProcessLookupError PythonFinalizationError RecursionError ReferenceError ResourceWarning RuntimeError RuntimeWarning StopAsyncIteration
	 StopIteration SyntaxError SyntaxWarning SystemError SystemExit TabError TimeoutError TypeError UnboundLocalError UnicodeDecodeError
	 UnicodeEncodeError UnicodeError UnicodeTranslateError UnicodeWarning UserWarning ValueError Warning WindowsError ZeroDivisionError
	 _IncompleteInputError`)

// pyBanned are builtins that run code, reach any attribute or module, or
// hand out the interpreter's namespaces. A program that also binds one of
// these names may still mean the builtin, so binding it does not help.
var pyBanned = pyNames("exec eval compile __import__ getattr setattr delattr globals locals vars breakpoint help")

// pyOld are the builtins only Python 2 has that run code or open a file. They
// are ordinary names in a program that binds them.
var pyOld = pyNames("apply execfile file reload")

// pyAttrs are the attributes of the objects a readable program can hold:
// strings, numbers, containers, files, matches, paths, dates and the like. A
// module's own attributes are in pyModules, and the methods that write a file
// in pyPathWrites.
var pyAttrs = pyNames(
	// str and bytes
	`capitalize casefold center count decode encode endswith expandtabs find format format_map fromhex hex index isalnum isalpha isascii
	 isdecimal isdigit isidentifier islower isnumeric isprintable isspace istitle isupper join ljust lower lstrip maketrans partition
	 removeprefix removesuffix rfind rindex rjust rpartition rsplit rstrip split splitlines startswith strip swapcase title translate
	 upper zfill`,
	// containers
	`add append appendleft clear copy default_factory difference difference_update discard elements extend extendleft fromkeys get insert
	 intersection intersection_update isdisjoint issubset issuperset items keys maxlen most_common move_to_end new_child parents pop popitem
	 popleft remove reverse rotate setdefault sort subtract symmetric_difference symmetric_difference_update total union update values
	 start step stop indices from_iterable close send throw`,
	// numbers
	`adjusted as_integer_ratio as_tuple bit_count bit_length compare conjugate copy_abs copy_negate copy_sign denominator exp fma from_bytes
	 from_decimal from_float imag is_finite is_infinite is_integer is_nan is_signed is_zero limit_denominator ln log10 normalize numerator
	 quantize real sqrt to_bytes to_eng_string to_integral_value digits exponent sign prec rounding`,
	// files; raw and detach lead to the class that opens a file by name
	`buffer closed encoding errors fileno flush getbuffer getvalue isatty line_buffering mode name newlines peek read read1 readable readinto
	 readinto1 readline readlines reconfigure seek seekable tell truncate writable write write_through writelines`,
	// regular expressions
	`end endpos expand findall finditer flags fullmatch group groupdict groupindex groups lastgroup lastindex match pattern pos re regs
	 search span string sub subn`,
	// paths and what the system says of them
	`absolute anchor as_posix as_uri cwd drive exists expanduser full_match glob home inode is_absolute is_block_device is_char_device is_dir
	 is_fifo is_file is_junction is_mount is_relative_to is_reserved is_socket is_symlink iterdir joinpath lstat owner parent parts path
	 read_bytes read_text readlink relative_to resolve rglob root samefile stat stem suffix suffixes walk with_name with_segments with_stem
	 with_suffix st_atime st_atime_ns st_birthtime st_blksize st_blocks st_ctime st_ctime_ns st_dev st_flags st_gen st_gid st_ino st_mode
	 st_mtime st_mtime_ns st_nlink st_rdev st_size st_uid used free columns lines sysname nodename release machine`,
	// dates and times
	`astimezone combine ctime date day days dst fold fromisocalendar fromisoformat fromordinal fromtimestamp fromutc hour isocalendar isoformat
	 isoweekday max microsecond microseconds min minute month now resolution second seconds strftime strptime time timestamp timetuple timetz
	 today toordinal total_seconds tzinfo tzname utc utcfromtimestamp utcnow utcoffset utctimetuple week weekday year tm_gmtoff tm_hour
	 tm_isdst tm_mday tm_min tm_mon tm_sec tm_wday tm_yday tm_year tm_zone`,
	// digests, compression, packed data, identifiers, addresses
	`block_size digest digest_size hexdigest compress decompress eof unconsumed_tail unused_data iter_unpack pack pack_into size unpack
	 unpack_from bytes bytes_le fields int node urn variant version fragment geturl hostname netloc password port query scheme username`,
	// errors
	`args characters_written colno doc end_lineno end_offset errno exceptions filename filename2 lineno msg object offset reason
	 strerror text with_traceback add_note code value`,
	// csv, json, difflib, textwrap, string, enum, functools, random, calendar
	`delimiter dialect fieldnames has_header line_num quotechar sniff writeheader writerow writerows default iterencode raw_decode compare
	 find_longest_match get_grouped_opcodes get_matching_blocks get_opcodes make_file make_table quick_ratio ratio real_quick_ratio set_seq1
	 set_seq2 set_seqs a b fill wrap width substitute safe_substitute template cache_clear cache_info hits misses currsize maxsize func
	 keywords getter setter deleter cdf inv_cdf mean pdf samples stdev variance choice choices gauss getrandbits randbytes randint random
	 randrange sample seed shuffle uniform formatmonth formatyear itermonthdates itermonthdays monthdatescalendar monthdayscalendar prmonth
	 pryear pformat pprint`,
	// the interpreter's version and flags
	`major micro minor releaselevel serial cache_tag dig epsilon mant_dig optimize utf8_mode verbose`,
	`__name__ __doc__ __file__ __version__`)

// pyUnsafeAttrs lead from a value to the interpreter's frames or to a class
// that opens files, or write a path. A program that gives an attribute of its
// own such a name may still mean the other, so it stays unreadable.
var pyUnsafeAttrs = pyNames(`raw detach mro gi_frame gi_code cr_frame cr_code ag_frame ag_code f_back f_builtins f_globals f_locals f_code
	 tb_frame tb_next func_globals func_code copy_into move move_into lchown`)

// pyModules are the modules a readable program may import, each with the
// attributes it may use, by what each does. A module's other attributes
// include the modules it imports itself (glob.os) and functions that take an
// attribute's name as text (operator.attrgetter), which reach anything.
var pyModules = map[string]map[string]pyAPI{
	"os":           pyOS,
	"os.path":      pyPathModule,
	"posixpath":    pyPathModule,
	"shutil":       pyShutil,
	"sys":          pySys,
	"io":           pyWith(pyReads("StringIO BytesIO TextIOWrapper SEEK_SET SEEK_END SEEK_CUR"), map[string]pyAPI{"open": {kind: pyOpen}}),
	"pathlib":      {"Path": {kind: pyPathType}, "PurePath": {kind: pyPathType}, "PosixPath": {kind: pyPathType}, "PurePosixPath": {kind: pyPathType}},
	"json":         pyReads("JSONDecodeError JSONDecoder JSONEncoder dump dumps load loads"),
	"json.decoder": pyReads("JSONDecodeError JSONDecoder"),
	"re": pyReads(`A ASCII DEBUG DOTALL I IGNORECASE M MULTILINE Match NOFLAG Pattern PatternError RegexFlag S U UNICODE VERBOSE X compile
		error escape findall finditer fullmatch match purge search split sub subn`),
	"collections": pyReads("ChainMap Counter OrderedDict UserDict UserList UserString defaultdict deque namedtuple"),
	"collections.abc": pyReads(`AsyncGenerator AsyncIterable AsyncIterator Awaitable ByteString Callable Collection Container Coroutine
		Generator Hashable ItemsView Iterable Iterator KeysView Mapping MappingView MutableMapping MutableSequence MutableSet Reversible
		Sequence Set Sized ValuesView`),
	"itertools": pyReads(`accumulate batched chain combinations combinations_with_replacement compress count cycle dropwhile filterfalse
		groupby islice pairwise permutations product repeat starmap takewhile tee zip_longest`),
	"functools": pyReads("cache cached_property cmp_to_key lru_cache partial partialmethod reduce total_ordering update_wrapper wraps"),
	"textwrap":  pyReads("TextWrapper dedent fill indent shorten wrap"),
	"glob":      pyReads("escape glob iglob translate"),
	"fnmatch":   pyReads("filter filterfalse fnmatch fnmatchcase translate"),
	"hashlib": pyReads(`algorithms_available algorithms_guaranteed blake2b blake2s file_digest md5 new pbkdf2_hmac scrypt sha1 sha224 sha256
		sha384 sha3_224 sha3_256 sha3_384 sha3_512 sha512 shake_128 shake_256`),
	"base64": pyReads(`a85decode a85encode b16decode b16encode b32decode b32encode b64decode b64encode b85decode b85encode decode
		decodebytes encode encodebytes standard_b64decode standard_b64encode urlsafe_b64decode urlsafe_b64encode`),
	"binascii": pyReads("Error Incomplete a2b_base64 a2b_hex a2b_qp a2b_uu b2a_base64 b2a_hex b2a_qp b2a_uu crc32 crc_hqx hexlify unhexlify"),
	"datetime": pyReads("MAXYEAR MINYEAR UTC date datetime time timedelta timezone tzinfo"),
	"time": pyReads(`altzone asctime clock_getres clock_gettime clock_gettime_ns ctime daylight get_clock_info gmtime localtime mktime
		monotonic monotonic_ns perf_counter perf_counter_ns process_time process_time_ns sleep strftime strptime struct_time thread_time
		thread_time_ns time time_ns timezone tzname`),
	"math": pyReads(`acos acosh asin asinh atan atan2 atanh cbrt ceil comb copysign cos cosh degrees dist e erf erfc exp exp2 expm1 fabs
		factorial floor fma fmod frexp fsum gamma gcd hypot inf isclose isfinite isinf isnan isqrt lcm ldexp lgamma log log10 log1p log2 modf
		nan nextafter perm pi pow prod radians remainder sin sinh sqrt sumprod tan tanh tau trunc ulp`),
	"statistics": pyReads(`NormalDist StatisticsError correlation covariance fmean geometric_mean harmonic_mean linear_regression mean median
		median_grouped median_high median_low mode multimode pstdev pvariance quantiles stdev variance`),
	"string": pyReads("Template ascii_letters ascii_lowercase ascii_uppercase capwords digits hexdigits octdigits printable punctuation whitespace"),
	"difflib": pyReads(`Differ HtmlDiff IS_CHARACTER_JUNK IS_LINE_JUNK Match SequenceMatcher context_diff diff_bytes get_close_matches ndiff
		restore unified_diff`),
	"pprint": pyReads("PrettyPrinter isreadable isrecursive pformat pp pprint saferepr"),
	"typing": pyReads(`AbstractSet Annotated Any AnyStr AsyncContextManager AsyncGenerator AsyncIterable AsyncIterator Awaitable BinaryIO
		Callable ChainMap ClassVar Collection Concatenate Container ContextManager Coroutine Counter DefaultDict Deque Dict Final FrozenSet
		Generator Generic Hashable IO ItemsView Iterable Iterator KeysView List Literal LiteralString Mapping MutableMapping MutableSequence
		MutableSet NamedTuple Never NewType NoReturn NotRequired Optional OrderedDict ParamSpec Pattern Match Protocol Required Reversible
		Self Sequence Set Sized Text TextIO Tuple Type TypeAlias TypeGuard TypeVar TypedDict Union Unpack ValuesView TYPE_CHECKING
		assert_never cast final get_args get_origin overload override runtime_checkable`),
	"dataclasses": pyReads("Field FrozenInstanceError InitVar KW_ONLY MISSING asdict astuple dataclass field fields is_dataclass replace"),
	"enum":        pyReads("Enum EnumMeta EnumType Flag IntEnum IntFlag StrEnum auto unique"),
	"random": pyReads(`Random SystemRandom betavariate choice choices expovariate gammavariate gauss getrandbits getstate lognormvariate
		normalvariate paretovariate randbytes randint random randrange sample seed setstate shuffle triangular uniform vonmisesvariate
		weibullvariate`),
	"uuid":   pyReads("NAMESPACE_DNS NAMESPACE_OID NAMESPACE_URL NAMESPACE_X500 UUID uuid1 uuid3 uuid4 uuid5 uuid6 uuid7 uuid8"),
	"struct": pyReads("Struct calcsize error iter_unpack pack pack_into unpack unpack_from"),
	"copy":   pyReads("Error copy deepcopy replace"),
	"operator": pyReads(`abs add and_ concat contains countOf delitem eq floordiv ge getitem gt iadd iand iconcat ifloordiv ilshift imatmul
		imod imul index indexOf inv invert ior ipow irshift is_ is_not isub itemgetter itruediv ixor le length_hint lshift lt matmul mod mul ne
		neg not_ or_ pos pow rshift setitem sub truediv truth xor`),
	"heapq":  pyReads("heapify heappop heappush heappushpop heapreplace merge nlargest nsmallest"),
	"bisect": pyReads("bisect bisect_left bisect_right insort insort_left insort_right"),
	"decimal": pyReads(`BasicContext Clamped Context Decimal DecimalException DecimalTuple DefaultContext DivisionByZero ExtendedContext
		FloatOperation Inexact InvalidOperation MAX_EMAX MAX_PREC MIN_EMIN Overflow ROUND_05UP ROUND_CEILING ROUND_DOWN ROUND_FLOOR
		ROUND_HALF_DOWN ROUND_HALF_EVEN ROUND_HALF_UP ROUND_UP Rounded Subnormal Underflow getcontext localcontext setcontext`),
	"fractions": pyReads("Fraction"),
	"unicodedata": pyReads(`bidirectional category combining decimal decomposition digit east_asian_width is_normalized lookup mirrored name
		normalize numeric unidata_version`),
	"html": pyReads("escape unescape"),
	"csv": pyReads(`Dialect DictReader DictWriter Error QUOTE_ALL QUOTE_MINIMAL QUOTE_NONE QUOTE_NONNUMERIC QUOTE_NOTNULL QUOTE_STRINGS
		Sniffer excel excel_tab field_size_limit get_dialect list_dialects reader register_dialect unix_dialect unregister_dialect writer`),
	"shlex":   pyReads("join quote split"),
	"tomllib": pyReads("TOMLDecodeError load loads"),
	"zlib": pyReads(`DEFLATED MAX_WBITS Z_BEST_COMPRESSION Z_BEST_SPEED Z_DEFAULT_COMPRESSION Z_DEFAULT_STRATEGY Z_FINISH adler32 compress
		compressobj crc32 decompress decompressobj error`),
	"hmac":    pyReads("HMAC compare_digest digest new"),
	"secrets": pyReads("SystemRandom choice compare_digest randbelow randbits token_bytes token_hex token_urlsafe"),
	"calendar": pyReads(`Calendar FRIDAY HTMLCalendar MONDAY SATURDAY SUNDAY THURSDAY TUESDAY TextCalendar WEDNESDAY calendar day_abbr day_name
		firstweekday isleap leapdays month month_abbr month_name monthcalendar monthrange prcal prmonth setfirstweekday timegm weekday
		weekheader`),
	"keyword":   pyReads("iskeyword issoftkeyword kwlist softkwlist"),
	"traceback": pyReads("format_exc format_exception format_exception_only format_tb print_exc print_exception print_tb"),
	"urllib.parse": pyReads(`ParseResult SplitResult parse_qs parse_qsl quote quote_from_bytes quote_plus unquote unquote_plus unquote_to_bytes
		urldefrag urlencode urljoin urlparse urlsplit urlunparse urlunsplit`),
	"__future__": pyReads(`absolute_import annotations division generator_stop generators nested_scopes print_function unicode_literals
		with_statement`),
}

var pyPathModule = pyReads(`abspath altsep basename commonpath commonprefix curdir defpath devnull dirname exists expanduser expandvars extsep
	getatime getctime getmtime getsize isabs isdevdrive isdir isfile isjunction islink ismount isreserved join lexists normcase normpath
	pardir pathsep realpath relpath samefile sameopenfile samestat sep split splitdrive splitext splitroot supports_unicode_filenames`)

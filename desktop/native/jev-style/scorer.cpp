// SPDX-License-Identifier: Apache-2.0
#include "llama.h"
#include "nlohmann/json.hpp"

#ifdef _WIN32
#include <fcntl.h>
#include <io.h>
#endif
#include <algorithm>
#include <cmath>
#include <cstdint>
#include <cstdlib>
#include <iostream>
#include <iterator>
#include <memory>
#include <stdexcept>
#include <string>
#include <thread>
#include <vector>

using json = nlohmann::json;
using Tokens = std::vector<llama_token>;

namespace {
// Jev-Style v3 readout_config.json and macjev-render-v1.
constexpr llama_token yes = 9542;
constexpr llama_token no = 874;
constexpr llama_token arrow = 1411;
constexpr double temperature = 0.8800546821789332;
constexpr int context_tokens = 4096;
constexpr int head_tokens = 2048;

Tokens encode(const llama_vocab *vocab, const std::string &text) {
    Tokens ids(text.size() + 1);
    int n = llama_tokenize(vocab, text.data(), static_cast<int>(text.size()),
                           ids.data(), static_cast<int>(ids.size()), false, false);
    if (n < 0) {
        throw std::runtime_error("could not encode text");
    }
    ids.resize(n);
    return ids;
}

using Context = std::unique_ptr<llama_context, decltype(&llama_free)>;

#ifdef OPENBOX_JEV_GPU
// A device being visible does not mean that the model ran on it. Observe
// placement of a matrix product while the scheduler evaluates the warm-up.
bool gpu_matmul = false;
bool observe_gpu(ggml_tensor *tensor, bool ask, void *) {
    if (ask && !gpu_matmul && tensor->op == GGML_OP_MUL_MAT && tensor->buffer) {
        auto device = ggml_backend_buft_get_device(ggml_backend_buffer_get_type(tensor->buffer));
        if (device) {
            auto type = ggml_backend_dev_type(device);
            gpu_matmul = type == GGML_BACKEND_DEVICE_TYPE_GPU || type == GGML_BACKEND_DEVICE_TYPE_IGPU;
        }
    }
    return false; // Observe only. Never request a synchronization or tensor readback.
}
#endif

// A Windows PC can have several adapters. Use exactly one, because llama.cpp
// otherwise splits the model across all of them. Integrated graphics share
// system memory with the CPU scorer, and their speed is not measured.
struct Adapter {
    bool discrete;
    uint64_t free, total;
};
constexpr uint64_t adapter_memory = 3ull << 30; // Weights, context and compute buffers.

// The discrete adapter with the most memory, or count when none has room.
constexpr size_t choose_adapter(const Adapter *adapters, size_t count) {
    size_t best = count;
    for (size_t i = 0; i < count; ++i) {
        if (adapters[i].discrete && adapters[i].free >= adapter_memory &&
            (best == count || adapters[i].total > adapters[best].total)) {
            best = i;
        }
    }
    return best;
}

// Every build of every target checks the choice.
constexpr uint64_t gib = 1ull << 30;
constexpr Adapter several[] = {{false, 32 * gib, 32 * gib}, {true, 7 * gib, 8 * gib}, {true, 15 * gib, 16 * gib}, {true, 15 * gib, 16 * gib}};
constexpr Adapter busy[] = {{true, 2 * gib, 24 * gib}, {true, 3 * gib, 4 * gib}};
static_assert(choose_adapter(several, 4) == 2, "use the first discrete adapter with the most memory");
static_assert(choose_adapter(several, 1) == 1, "leave integrated graphics to the CPU scorer");
static_assert(choose_adapter(busy, 2) == 1, "skip an adapter without free memory");
static_assert(choose_adapter(busy, 1) == 1, "use the CPU scorer when no adapter has room");
static_assert(choose_adapter(nullptr, 0) == 0, "use the CPU scorer without an adapter");

Context new_context(llama_model *model, bool large, bool gpu, bool overflow) {
    auto params = llama_context_default_params();
#ifdef OPENBOX_JEV_GPU
    params.cb_eval = observe_gpu;
#endif
    params.n_ctx = context_tokens;
    params.n_batch = large ? head_tokens : context_tokens;
    params.n_ubatch = large ? head_tokens : 1024;
    params.n_outputs_max = 3;
    const auto cores = std::thread::hardware_concurrency();
    unsigned limit = overflow ? 2u : 4u;
#if defined(__APPLE__) && defined(__aarch64__) && defined(GGML_USE_BLAS)
    // The shared fallback must drain the queue on its own. Match the
    // per-process reservation in jevslots.go on larger Apple Silicon Macs.
    if (large && !gpu && !overflow && cores >= 12) limit = 6u;
#endif
    params.n_threads = params.n_threads_batch = std::clamp(cores, 1u, limit);
    if (large) {
        params.attention_type = LLAMA_ATTENTION_TYPE_NON_CAUSAL;
        params.flash_attn_type = gpu ? LLAMA_FLASH_ATTN_TYPE_AUTO : LLAMA_FLASH_ATTN_TYPE_DISABLED;
    }
    return Context(llama_init_from_model(model, params), llama_free);
}

json score(llama_model *model, llama_context *ctx, const json &request, bool large) {
    const auto *vocab = llama_model_get_vocab(model);
    if (encode(vocab, " yes") != Tokens{yes} || encode(vocab, " no") != Tokens{no} ||
        encode(vocab, " ->") != Tokens{arrow}) {
        throw std::runtime_error("unexpected readout tokens");
    }

    const auto options = request.at("options").get<std::vector<std::string>>();
    if (options != std::vector<std::string>{"compliant", "violating", "insufficient"}) {
        throw std::runtime_error("unexpected options");
    }
    Tokens ids;
    auto add = [&](const std::string &text) {
        auto piece = encode(vocab, text);
        ids.insert(ids.end(), piece.begin(), piece.end());
    };
    add("State:\n");
    add(request.at("state").get<std::string>());
    add("\n\n");
    const auto prefix_size = ids.size();
    add("Question [choice]: " + request.at("question").get<std::string>() + "\nOptions:\n");
    // The v4.2 choice template puts the verdict slot on the option
    // line. The smaller checkpoint needs a separate verdict rubric.
    if (!large) {
        for (const auto &option : options) {
            add("- ");
            add(option);
            add("\n");
        }
        add("Judge each option:\n");
    }
    std::vector<size_t> slots;
    for (const auto &option : options) {
        if (large) add("- ");
        add(option);
        slots.push_back(ids.size());
        ids.push_back(arrow);
        add("\n");
    }
    if (ids.size() > context_tokens || ids.size() - prefix_size > head_tokens) {
        throw std::runtime_error("input exceeds the context budget");
    }

    // Clear all prior sequence state, including when two providers
    // ask identical questions. Never reuse one action as another's prefix.
    llama_memory_clear(llama_get_memory(ctx), true);
    auto decode = [&](size_t begin, size_t end) {
        auto batch = llama_batch_init(static_cast<int32_t>(end - begin), 0, 1);
        batch.n_tokens = static_cast<int32_t>(end - begin);
        for (size_t i = begin; i < end; ++i) {
            auto j = i - begin;
            batch.token[j] = ids[i];
            batch.pos[j] = static_cast<llama_pos>(i);
            batch.n_seq_id[j] = 1;
            batch.seq_id[j][0] = 0;
            batch.logits[j] = std::find(slots.begin(), slots.end(), i) != slots.end();
        }
        const int status = llama_decode(ctx, batch);
        llama_batch_free(batch);
        if (status != 0) throw std::runtime_error("model decode failed");
    };
    // v4.2 attends within each complete block, and to earlier blocks.
    // Keep the same bounded input contract as the lightweight scorer.
    if (large) {
        for (size_t i = 0; i < prefix_size; i += head_tokens) {
            decode(i, std::min(prefix_size, i + head_tokens));
        }
    }
    const size_t offset = large ? prefix_size : 0;
    decode(offset, ids.size());
    std::vector<double> weights;
    for (const auto slot : slots) {
        const float *logits = llama_get_logits_ith(ctx, static_cast<int32_t>(slot - offset));
        if (!logits || !std::isfinite(logits[yes]) || !std::isfinite(logits[no])) {
            throw std::runtime_error("missing readout logits");
        }
        weights.push_back((static_cast<double>(logits[yes]) - logits[no]) / (large ? 0.8813575635811984 : temperature));
    }
    const auto winner = std::max_element(weights.begin(), weights.end());
    const auto answer = options[std::distance(weights.begin(), winner)];
    const auto peak = *winner;
    double total = 0;
    for (auto &weight : weights) {
        weight = std::exp(weight - peak);
        total += weight;
    }
    json probabilities = json::object();
    for (size_t i = 0; i < options.size(); i++) {
        probabilities[options[i]] = weights[i] / total;
    }
    return {{"answer", answer}, {"probabilities", probabilities}};
}
} // namespace

int main(int argc, char **argv) {
#ifdef _WIN32
    _setmode(_fileno(stdin), _O_BINARY);
    _setmode(_fileno(stdout), _O_BINARY);
#endif
    const bool overflow = argc == 3 && std::string(argv[2]) == "--stream-v42-overflow";
#ifdef OPENBOX_JEV_GPU
    if (overflow) return 2;
#endif
    const bool large = overflow || (argc == 3 && std::string(argv[2]) == "--stream-v42");
    const bool stream = large || (argc == 3 && std::string(argv[2]) == "--stream");
    if (argc != 2 && !stream) {
        return 2;
    }
    try {
        if (stream) {
            std::cout << "openbox-jev-stream-v1\n" << std::flush;
        }
#if defined(__APPLE__) && defined(GGML_USE_BLAS) && !defined(OPENBOX_JEV_GPU)
        // Accelerate manages its own thread pool outside llama's thread limits.
        if (overflow && setenv("VECLIB_MAXIMUM_THREADS", "2", 1) != 0) return 1;
#endif
        llama_log_set([](ggml_log_level, const char *, void *) {}, nullptr);
        llama_backend_init();
        auto params = llama_model_default_params();
#ifdef OPENBOX_JEV_GPU
        if (!large || !llama_supports_gpu_offload()) return 1;
#ifdef OPENBOX_JEV_VULKAN
        // The engine then checks this adapter's answers before trusting it.
        std::vector<Adapter> adapters(ggml_backend_dev_count());
        for (size_t i = 0; i < adapters.size(); ++i) {
            auto device = ggml_backend_dev_get(i);
            size_t free = 0, total = 0;
            ggml_backend_dev_memory(device, &free, &total);
            adapters[i] = {ggml_backend_dev_type(device) == GGML_BACKEND_DEVICE_TYPE_GPU, free, total};
        }
        const auto chosen = choose_adapter(adapters.data(), adapters.size());
        if (chosen == adapters.size()) return 1;
        ggml_backend_dev_t selected[] = {ggml_backend_dev_get(chosen), nullptr};
        params.devices = selected;
#endif
        params.n_gpu_layers = 999;
#else
        params.n_gpu_layers = 0;
#if defined(__APPLE__) && defined(__aarch64__) && defined(GGML_USE_BLAS)
        // Repacked CPU weights select quantized activation kernels even for
        // large batches. Keep v4.2 weights mapped so Accelerate can use float
        // products, avoiding a private weight copy and reducing Metal drift.
        if (large) {
            params.use_extra_bufts = false;
#ifdef OPENBOX_JEV_CPU_REPACK
            // Use the same arithmetic for both thread budgets. Only standalone
            // CPU builds can trade private memory for throughput.
            params.use_extra_bufts = std::thread::hardware_concurrency() >= 12;
#endif
        }
#endif
#endif
        std::unique_ptr<llama_model, decltype(&llama_model_free)> model(nullptr, llama_model_free);
        Context ctx(nullptr, llama_free);
        do {
            // The streaming protocol accepts one compact JSON request per line.
            // Bound each frame while reading, before the parser allocates it.
            std::string input;
            int c;
            while ((c = std::cin.get()) != EOF && (!stream || c != '\n')) {
                if (input.size() == 131072) {
                    return 2;
                }
                input.push_back(static_cast<char>(c));
            }
            if (stream && c == EOF) {
                return input.empty() && std::cin.eof() ? 0 : 2;
            }
            const auto request = json::parse(input);
            if (!ctx) {
                model.reset(llama_model_load_from_file(argv[1], params));
                if (!model) return 1;
                ctx = new_context(model.get(), large, params.n_gpu_layers > 0, overflow);
                if (!ctx) return 1;
            }
            auto result = score(model.get(), ctx.get(), request, large);
#ifdef OPENBOX_JEV_GPU
            if (!gpu_matmul) return 1;
#endif
            std::cout << result.dump() << '\n' << std::flush;
            if (!std::cout) {
                return 1;
            }
        } while (stream);
        return 0;
    } catch (const std::exception &) {
        return 1;
    }
}

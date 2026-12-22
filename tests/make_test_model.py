# tiny random-weight Qwen3.5-architecture model with the real tokenizer, for plumbing tests only
import sys,numpy as np,gguf
V=__import__('os').environ['LLAMA_DIR']+'/models/ggml-vocab-qwen35.gguf'
out,E,L=sys.argv[1],int(sys.argv[2]),int(sys.argv[3])
r=gguf.GGUFReader(V); w=gguf.GGUFWriter(out,'qwen35')
from gguf import GGUFValueType as T
for k,f in r.fields.items():
    if k.startswith('tokenizer.') and 'chat_template' not in k:
        t=f.types[0]; w.add_key_value(k,f.contents(),t,f.types[1] if t==T.ARRAY else None)
nv=len(r.fields['tokenizer.ggml.tokens'].data)
w.add_chat_template("{% for m in messages %}<|im_start|>{{m.role}}\n{{m.content}}<|im_end|>\n{% endfor %}<|im_start|>assistant\n")
H=4;K=E//H;FF=E*2;DS=K;G=4;DT=8
w.add_block_count(L);w.add_context_length(8192);w.add_embedding_length(E);w.add_feed_forward_length(FF);w.add_head_count(H);w.add_head_count_kv(2);w.add_key_length(K);w.add_value_length(K);w.add_layer_norm_rms_eps(1e-6);w.add_rope_freq_base(1e6)
w.add_rope_dimension_sections([K//2-2*(K//8),K//8,K//8,0]);w.add_uint32('qwen35.rope.dimension_count',K)
for k,v in dict(conv_kernel=4,inner_size=E*2,state_size=DS,time_step_rank=DT,group_count=G).items(): w.add_uint32('qwen35.ssm.'+k,v)
w.add_uint32('qwen35.full_attention_interval',4)
g=np.random.default_rng(1);f=lambda *s:(g.standard_normal(s)*0.05).astype(np.float32);one=lambda n:np.ones(n,np.float32)
w.add_tensor('token_embd.weight',f(nv,E));w.add_tensor('output_norm.weight',one(E))
kd=DS*G;vd=DS*DT
for i in range(L):
    b=f'blk.{i}.';w.add_tensor(b+'attn_norm.weight',one(E));w.add_tensor(b+'post_attention_norm.weight',one(E))
    if (i+1)%4==0:
        w.add_tensor(b+'attn_q.weight',f(E*2,E));w.add_tensor(b+'attn_k.weight',f(K*2,E));w.add_tensor(b+'attn_v.weight',f(K*2,E));w.add_tensor(b+'attn_output.weight',f(E,E))
        w.add_tensor(b+'attn_q_norm.weight',one(K));w.add_tensor(b+'attn_k_norm.weight',one(K))
    else:
        w.add_tensor(b+'attn_qkv.weight',f(kd*2+vd,E));w.add_tensor(b+'attn_gate.weight',f(vd,E));w.add_tensor(b+'ssm_conv1d.weight',f(kd*2+vd,4))
        w.add_tensor(b+'ssm_dt.bias',f(DT));w.add_tensor(b+'ssm_a',f(DT));w.add_tensor(b+'ssm_beta.weight',f(DT,E));w.add_tensor(b+'ssm_alpha.weight',f(DT,E))
        w.add_tensor(b+'ssm_norm.weight',one(DS));w.add_tensor(b+'ssm_out.weight',f(E,vd))
    w.add_tensor(b+'ffn_gate.weight',f(FF,E));w.add_tensor(b+'ffn_down.weight',f(E,FF));w.add_tensor(b+'ffn_up.weight',f(FF,E))
w.write_header_to_file();w.write_kv_data_to_file();w.write_tensors_to_file();w.close()
